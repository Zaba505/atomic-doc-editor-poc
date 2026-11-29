package selfsigned

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/rand/v2"
	"net"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

// testNow is the fixed time every test makes its certificate at, in whole
// seconds as X.509 stores it.
func testNow() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }

// testRandom is a seeded ChaCha8. Every call returns a reader that yields the
// same bytes, so a second one predicts what New read from the first.
func testRandom() io.Reader {
	return rand.NewChaCha8([32]byte{'a', 't', 'o', 'm', 'i', 'c', '-', 'd', 'o', 'c', '-', 'e', 'd', 'i', 't', 'o', 'r'})
}

func newTestCert(t *testing.T) tls.Certificate {
	t.Helper()
	cert, err := New(testRandom(), testNow(), []string{"localhost", "127.0.0.1", "::1"})
	require.NoError(t, err)
	return cert
}

func onlyPool(t *testing.T, cert tls.Certificate) *x509.CertPool {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(cert.Leaf)
	return pool
}

func TestNew_properties(t *testing.T) {
	t.Parallel()
	now := testNow()
	cert := newTestCert(t)

	require.Len(t, cert.Certificate, 1)
	require.NotNil(t, cert.Leaf)
	require.Equal(t, cert.Certificate[0], cert.Leaf.Raw)

	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	require.True(t, ok, "PrivateKey is %T, not *ecdsa.PrivateKey", cert.PrivateKey)
	require.Equal(t, elliptic.P256(), key.Curve)
	pub, ok := cert.Leaf.PublicKey.(*ecdsa.PublicKey)
	require.True(t, ok, "Leaf.PublicKey is %T, not *ecdsa.PublicKey", cert.Leaf.PublicKey)
	require.True(t, pub.Equal(&key.PublicKey))

	require.Equal(t, x509.ECDSAWithSHA256, cert.Leaf.SignatureAlgorithm)
	require.Equal(t, []string{"localhost"}, cert.Leaf.DNSNames)
	require.Len(t, cert.Leaf.IPAddresses, 2)
	require.True(t, cert.Leaf.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")), "IPAddresses[0] is %s", cert.Leaf.IPAddresses[0])
	require.True(t, cert.Leaf.IPAddresses[1].Equal(net.ParseIP("::1")), "IPAddresses[1] is %s", cert.Leaf.IPAddresses[1])

	require.True(t, cert.Leaf.NotBefore.Equal(now.Add(-time.Hour)), "NotBefore is %s", cert.Leaf.NotBefore)
	require.True(t, cert.Leaf.NotAfter.Equal(now.Add(397*24*time.Hour)), "NotAfter is %s", cert.Leaf.NotAfter)

	require.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, cert.Leaf.ExtKeyUsage)
	require.Equal(t, x509.KeyUsageDigitalSignature, cert.Leaf.KeyUsage)
	require.True(t, cert.Leaf.BasicConstraintsValid)
	require.False(t, cert.Leaf.IsCA)
	require.Equal(t, "atomic-doc-editor", cert.Leaf.Subject.CommonName)

	b := make([]byte, 16)
	_, err := io.ReadFull(testRandom(), b)
	require.NoError(t, err)
	require.Zero(t, new(big.Int).SetBytes(b).Cmp(cert.Leaf.SerialNumber), "serial is %s", cert.Leaf.SerialNumber)
}

func TestNew_hostOrder(t *testing.T) {
	t.Parallel()
	cert, err := New(testRandom(), testNow(), []string{"::1", "b.example", "127.0.0.1", "a.example"})
	require.NoError(t, err)
	require.Equal(t, []string{"b.example", "a.example"}, cert.Leaf.DNSNames)
	require.Len(t, cert.Leaf.IPAddresses, 2)
	require.True(t, cert.Leaf.IPAddresses[0].Equal(net.ParseIP("::1")))
	require.True(t, cert.Leaf.IPAddresses[1].Equal(net.ParseIP("127.0.0.1")))
}

func TestNew_verify(t *testing.T) {
	t.Parallel()
	now := testNow()
	cert := newTestCert(t)
	pool := onlyPool(t, cert)

	opts := func(name string, at time.Time) x509.VerifyOptions {
		return x509.VerifyOptions{
			DNSName:     name,
			Roots:       pool,
			CurrentTime: at,
			KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
	}

	t.Run("localhost now", func(t *testing.T) {
		t.Parallel()
		_, err := cert.Leaf.Verify(opts("localhost", now))
		require.NoError(t, err)
	})
	t.Run("127.0.0.1 now", func(t *testing.T) {
		t.Parallel()
		_, err := cert.Leaf.Verify(opts("127.0.0.1", now))
		require.NoError(t, err)
	})
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		_, err := cert.Leaf.Verify(opts("localhost", now.Add(398*24*time.Hour)))
		require.Error(t, err)
		var invalid x509.CertificateInvalidError
		require.ErrorAs(t, err, &invalid)
		require.Equal(t, x509.Expired, invalid.Reason)
	})
	t.Run("other name", func(t *testing.T) {
		t.Parallel()
		_, err := cert.Leaf.Verify(opts("example.com", now))
		require.Error(t, err)
		var hostErr x509.HostnameError
		require.ErrorAs(t, err, &hostErr)
	})
}

func TestNew_handshake(t *testing.T) {
	t.Parallel()
	now := testNow()
	cert := newTestCert(t)
	pool := onlyPool(t, cert)

	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})

	ctx := t.Context()
	server := tls.Server(serverConn, &tls.Config{
		Certificates: []tls.Certificate{cert},
		Time:         func() time.Time { return now },
	})
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.HandshakeContext(ctx) }()

	client := tls.Client(clientConn, &tls.Config{
		RootCAs:    pool,
		ServerName: "localhost",
		Time:       func() time.Time { return now },
	})
	require.NoError(t, client.HandshakeContext(ctx))
	require.NoError(t, <-serverErr)

	peers := client.ConnectionState().PeerCertificates
	require.NotEmpty(t, peers)
	require.Equal(t, cert.Certificate[0], peers[0].Raw)
}

func TestNew_errors(t *testing.T) {
	t.Parallel()
	now := testNow()

	t.Run("no hosts", func(t *testing.T) {
		t.Parallel()
		for _, hosts := range [][]string{nil, {}} {
			_, err := New(iotest.ErrReader(errors.New("read before hosts were checked")), now, hosts)
			require.ErrorIs(t, err, ErrNoHosts, "hosts %#v", hosts)
		}
	})

	t.Run("invalid host", func(t *testing.T) {
		t.Parallel()
		long := strings.Repeat("a", 64)
		for _, host := range []string{
			"",
			"local host",
			"localhost:8443",
			"[::1]",
			"a..b",
			"-bad",
			"bad-",
			"a.-b",
			"fe80::1%eth0",
			long,
			long + ".example",
			"bücher.example",
			"under_score",
			"trailing.",
			strings.Repeat("a.", 126) + "ab",
		} {
			_, err := New(iotest.ErrReader(errors.New("read before hosts were checked")), now, []string{"localhost", host})
			require.ErrorIs(t, err, ErrInvalidHost, "host %q", host)
			require.Contains(t, err.Error(), fmt.Sprintf("%q", host))
		}
	})

	t.Run("valid edge names", func(t *testing.T) {
		t.Parallel()
		for _, host := range []string{
			strings.Repeat("a", 63),
			strings.Repeat("a.", 126) + "a",
			"x-1.Example-2.test",
			"1.2.3",
		} {
			cert, err := New(testRandom(), now, []string{host})
			require.NoError(t, err, "host %q", host)
			require.Equal(t, []string{host}, cert.Leaf.DNSNames)
		}
	})

	t.Run("reader error", func(t *testing.T) {
		t.Parallel()
		errBoom := errors.New("boom")
		_, err := New(iotest.ErrReader(errBoom), now, []string{"localhost"})
		require.ErrorIs(t, err, errBoom)
	})

	t.Run("short reader", func(t *testing.T) {
		t.Parallel()
		_, err := New(bytes.NewReader(make([]byte, 8)), now, []string{"localhost"})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})

	t.Run("zero serial", func(t *testing.T) {
		t.Parallel()
		_, err := New(bytes.NewReader(make([]byte, 16)), now, []string{"localhost"})
		require.ErrorIs(t, err, ErrZeroSerial)
	})
}

func TestFingerprint(t *testing.T) {
	t.Parallel()

	t.Run("abc", func(t *testing.T) {
		t.Parallel()
		got := Fingerprint(tls.Certificate{Certificate: [][]byte{[]byte("abc")}})
		require.Equal(t, "BA:78:16:BF:8F:01:CF:EA:41:41:40:DE:5D:AE:22:23:B0:03:61:A3:96:17:7A:9C:B4:10:FF:61:F2:00:15:AD", got)
	})

	t.Run("new certificate", func(t *testing.T) {
		t.Parallel()
		cert := newTestCert(t)
		got := Fingerprint(cert)
		require.Regexp(t, regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`), got)

		sum := sha256.Sum256(cert.Leaf.Raw)
		pairs := make([]string, len(sum))
		for i, v := range sum {
			pairs[i] = fmt.Sprintf("%02X", v)
		}
		require.Equal(t, strings.Join(pairs, ":"), got)
	})

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, Fingerprint(tls.Certificate{}))
	})
}
