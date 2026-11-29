// Package selfsigned makes the editor's per-run TLS certificate: a
// self-signed ECDSA P-256 server certificate for the loopback names, made in
// memory from a random source and a time (design D12).
//
// It knows nothing about HTTP, atomic or the rest of the module. It never
// reads the clock or the system's random source itself, and nothing it makes
// is written to disk, logged or kept after New returns.
package selfsigned

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"time"
)

var (
	// ErrNoHosts is returned, unwrapped, when New is given no hosts.
	ErrNoHosts = errors.New("selfsigned: no hosts")
	// ErrInvalidHost is returned wrapped, with the offending host quoted, so
	// match it with errors.Is.
	ErrInvalidHost = errors.New("selfsigned: host is neither an IP address nor a DNS name")
	// ErrZeroSerial is returned, unwrapped, when the 16 serial-number bytes
	// read from random are all zero.
	ErrZeroSerial = errors.New("selfsigned: zero serial number")
)

const (
	commonName   = "atomic-doc-editor"
	serialBytes  = 16
	validBefore  = time.Hour
	validFor     = 397 * 24 * time.Hour
	maxNameBytes = 253
	maxLabel     = 63
)

// New returns a self-signed TLS server certificate for hosts, made in memory
// (D12).
//   - hosts are DNS names or IP literals, at least one; nil or empty is
//     ErrNoHosts. Each IP (without a zone) goes in IPAddresses and each name
//     in DNSNames, in the order of hosts. A DNS name is 1 to 253 bytes of
//     dot-separated labels, each 1 to 63 ASCII letters, digits and hyphens,
//     not starting or ending with a hyphen. Anything else is an error that
//     wraps ErrInvalidHost and names the host. Hosts are checked before
//     anything is read from random.
//   - The serial number is the first read from random: 16 bytes with
//     io.ReadFull, as an unsigned big-endian integer. A read error is returned
//     wrapped. Zero is ErrZeroSerial, because RFC 5280 requires a positive
//     serial.
//   - The key is ecdsa.GenerateKey(elliptic.P256(), random), and
//     x509.CreateCertificate(random, …) signs the template with itself (ECDSA
//     with SHA-256). In Go 1.27 ecdsa.GenerateKey and ECDSA signing ignore
//     random and use the system's secure source unless
//     GODEBUG=cryptocustomrand=1 is set, so the key and the signature never
//     depend on random. Only the serial number does.
//   - Valid from now − 1h to now + 397 days. Key usage: digital signature.
//     Extended key usage: server auth only. Not a CA. Subject CN:
//     "atomic-doc-editor".
//   - The result has Certificate (the one DER), PrivateKey (the
//     *ecdsa.PrivateKey) and Leaf set. Nothing is written anywhere.
func New(random io.Reader, now time.Time, hosts []string) (tls.Certificate, error) {
	dnsNames, ips, err := splitHosts(hosts)
	if err != nil {
		return tls.Certificate{}, err
	}

	b := make([]byte, serialBytes)
	if _, err := io.ReadFull(random, b); err != nil {
		return tls.Certificate{}, fmt.Errorf("selfsigned: read serial number: %w", err)
	}
	serial := new(big.Int).SetBytes(b)
	if serial.Sign() == 0 {
		return tls.Certificate{}, ErrZeroSerial
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), random)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("selfsigned: generate key: %w", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             now.Add(-validBefore),
		NotAfter:              now.Add(validFor),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(random, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("selfsigned: create certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("selfsigned: parse certificate: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

// Fingerprint is the SHA-256 of c.Certificate[0] as colon-separated
// upper-case hex pairs, the form browsers show in their certificate viewers.
// It is "" when c has no certificate.
func Fingerprint(c tls.Certificate) string {
	if len(c.Certificate) == 0 {
		return ""
	}
	sum := sha256.Sum256(c.Certificate[0])
	pairs := make([]string, len(sum))
	for i, v := range sum {
		pairs[i] = strings.ToUpper(hex.EncodeToString([]byte{v}))
	}
	return strings.Join(pairs, ":")
}

// splitHosts sorts hosts into DNS names and IP addresses, keeping their
// order, and rejects anything that is neither.
func splitHosts(hosts []string) ([]string, []net.IP, error) {
	if len(hosts) == 0 {
		return nil, nil, ErrNoHosts
	}
	var dnsNames []string
	var ips []net.IP
	for _, h := range hosts {
		if addr, err := netip.ParseAddr(h); err == nil {
			if addr.Zone() != "" {
				return nil, nil, fmt.Errorf("%w: %q", ErrInvalidHost, h)
			}
			ips = append(ips, net.IP(addr.AsSlice()))
			continue
		}
		if !isDNSName(h) {
			return nil, nil, fmt.Errorf("%w: %q", ErrInvalidHost, h)
		}
		dnsNames = append(dnsNames, h)
	}
	return dnsNames, ips, nil
}

// isDNSName reports whether s is 1 to 253 bytes of dot-separated labels, each
// of 1 to 63 ASCII letters, digits and hyphens, with no label starting or
// ending with a hyphen.
func isDNSName(s string) bool {
	if len(s) == 0 || len(s) > maxNameBytes {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if len(label) == 0 || len(label) > maxLabel {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-':
			default:
				return false
			}
		}
	}
	return true
}
