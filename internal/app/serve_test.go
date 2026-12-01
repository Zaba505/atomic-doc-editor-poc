package app_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"math/big"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus/http/httpserver/httpservertest"
	"github.com/z5labs/humus/humustest"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

// serviceCookie is the session cookie's name on the default port.
const serviceCookie = "__Host-docedit-8443"

// The link and the fingerprint as Init prints them, each with the part a
// client needs captured.
var (
	linkLine        = regexp.MustCompile(`^atomic-doc-editor: open (https://\S+)  \(project `)
	fingerprintLine = regexp.MustCompile(`^atomic-doc-editor: the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 ((?:[0-9A-F]{2}:){31}[0-9A-F]{2}), then proceed$`)
	bannerDiv       = regexp.MustCompile(`(?s)<div id="banner">(.*?)</div>`)
)

// session is a client of a running app that trusts only the certificate the
// run printed, holding the session cookie once it has one.
type session struct {
	run    *serviceRun
	leaf   *x509.Certificate
	client *http.Client
	// granted is the cookie the token exchange set, and cookie the one
	// requests carry: nil until login.
	granted, cookie *http.Cookie
}

// printed is the link and the fingerprint the run wrote to stderr.
func printed(t *testing.T, r *serviceRun) (link *url.URL, fingerprint string) {
	t.Helper()
	var rawLink string
	for _, l := range r.stderrLines(t) {
		if m := linkLine.FindStringSubmatch(l); m != nil {
			require.Empty(t, rawLink, "stderr has two links")
			rawLink = m[1]
		}
		if m := fingerprintLine.FindStringSubmatch(l); m != nil {
			require.Empty(t, fingerprint, "stderr has two fingerprints")
			fingerprint = m[1]
		}
	}
	require.NotEmpty(t, rawLink, "stderr: %s", r.proc.Stderr())
	require.NotEmpty(t, fingerprint, "stderr: %s", r.proc.Stderr())
	link, err := url.Parse(rawLink)
	require.NoError(t, err)
	return link, fingerprint
}

// colonHex is b's bytes as colon-separated upper-case hex pairs, the form of
// the printed fingerprint.
func colonHex(b []byte) string {
	pairs := make([]string, len(b))
	for i, v := range b {
		pairs[i] = strings.ToUpper(hex.EncodeToString([]byte{v}))
	}
	return strings.Join(pairs, ":")
}

// pinnedClient is th.HTTPClient() accepting exactly the certificate whose
// SHA-256 is fingerprint, and following no redirect. It sets the TLS config
// on a clone of the client's transport, so nothing else sees the pin.
func pinnedClient(t *testing.T, th *humustest.Host, fingerprint string) *http.Client {
	t.Helper()
	c := th.HTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	require.True(t, ok, "th.HTTPClient()'s transport is a %T", c.Transport)
	tr = tr.Clone()
	tr.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no peer certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if got := colonHex(sum[:]); got != fingerprint {
				return errors.New("leaf SHA-256 " + got + " is not the printed " + fingerprint)
			}
			return nil
		},
	}
	c.Transport = tr
	c.CheckRedirect = noRedirect
	return c
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// connect makes the first request through th.HTTPClient() pinned to the
// printed fingerprint: the printed link, the run's one token exchange. It
// requires that the exchange succeeds with §8.1's 303 and cookie
// attributes, and keeps the cookie for login. Every later request goes
// through httpservertest.NewClient with a pool holding only the leaf that
// request was served.
func connect(t *testing.T, r *serviceRun) *session {
	t.Helper()
	link, fingerprint := printed(t, r)
	require.Equal(t, r.linkAddr, link.Host)
	require.Equal(t, "/", link.Path)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link.String(), nil)
	require.NoError(t, err)
	resp, err := pinnedClient(t, r.th, fingerprint).Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	require.Equal(t, "/", resp.Header.Get("Location"))
	require.NotNil(t, resp.TLS)
	require.NotEmpty(t, resp.TLS.PeerCertificates)
	leaf := resp.TLS.PeerCertificates[0]

	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == serviceCookie {
			require.Nil(t, cookie, "two session cookies")
			cookie = c
		}
	}
	require.NotNil(t, cookie, "no %s cookie: %v", serviceCookie, resp.Header.Values("Set-Cookie"))
	require.Equal(t, "/", cookie.Path)
	require.True(t, cookie.Secure)
	require.True(t, cookie.HttpOnly)
	require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	require.Equal(t, link.Query().Get("token"), cookie.Value)

	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	client := httpservertest.NewClient(r.th, pool)
	client.CheckRedirect = noRedirect
	return &session{
		run:     r,
		leaf:    leaf,
		client:  client,
		granted: &http.Cookie{Name: cookie.Name, Value: cookie.Value},
	}
}

// url is the absolute URL of target on the app.
func (s *session) url(target string) string {
	return "https://" + s.run.linkAddr + target
}

// do sends req, with the session cookie once login has been called, and
// returns the response and its whole body.
func (s *session) do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	if s.cookie != nil {
		req.AddCookie(s.cookie)
	}
	resp, err := s.client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp, string(body)
}

// get is a GET of target; htmx marks it as an htmx request.
func (s *session) get(t *testing.T, target string, htmx bool) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.url(target), nil)
	require.NoError(t, err)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	return s.do(t, req)
}

// login sends the cookie connect's token exchange granted with every later
// request. The token itself is never sent again.
func (s *session) login() {
	s.cookie = s.granted
}

// callsOf is the requests of every call of method the sidecar served, in
// order.
func callsOf[M proto.Message](r *serviceRun, method string) []M {
	var out []M
	for _, c := range r.sidecar.Calls() {
		if c.method == method {
			out = append(out, c.req.(M))
		}
	}
	return out
}

func TestServeLinkAndCertificate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{})
		r.listening(t)

		// The token is the first 32 bytes of the seeded stream, and the
		// certificate's serial the next 16.
		stream := rand.NewChaCha8(serviceSeed())
		token := make([]byte, 32)
		_, err := io.ReadFull(stream, token)
		require.NoError(t, err)
		serial := make([]byte, 16)
		_, err = io.ReadFull(stream, serial)
		require.NoError(t, err)

		link, _ := printed(t, r)
		require.Equal(t, web.TokenText(token), link.Query().Get("token"))

		s := connect(t, r)
		require.Equal(t, []string{"localhost"}, s.leaf.DNSNames)
		require.Len(t, s.leaf.IPAddresses, 1)
		require.True(t, s.leaf.IPAddresses[0].Equal(net.IPv4(127, 0, 0, 1)), "IP SAN %v", s.leaf.IPAddresses[0])
		require.Equal(t, r.start.Add(-time.Hour).UTC(), s.leaf.NotBefore.UTC())
		require.Equal(t, 0, new(big.Int).SetBytes(serial).Cmp(s.leaf.SerialNumber), "serial %v", s.leaf.SerialNumber)

		// The pool trusts the leaf for the name the link uses.
		pool := x509.NewCertPool()
		pool.AddCert(s.leaf)
		_, err = s.leaf.Verify(x509.VerifyOptions{
			DNSName:     link.Hostname(),
			Roots:       pool,
			CurrentTime: r.start,
			KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		require.NoError(t, err)

		r.stop(t)
	})
}

func TestServeSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{})
		r.listening(t)
		s := connect(t, r)

		resp, body := s.get(t, "/", false)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, "body: %s", body)
		require.Equal(t, startupMethods(), r.sidecar.Methods(), "a request without the session reached the sidecar")

		s.login()
		resp, body = s.get(t, "/", false)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Equal(t, "HTTP/2.0", resp.Proto)
		require.Contains(t, body, `<div id="banner">`)

		r.stop(t)
	})
}

// TestServeOpenSaveRecordPush runs the whole stack, web, editor, atomicrpc
// and the fake sidecar: it opens README.md, saves it, records it and
// pushes the view.
func TestServeOpenSaveRecordPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			saved   = "# p\n\nEdited in the browser.\n"
			message = "edit the readme"
		)
		r := startService(t, serviceOptions{})
		r.listening(t)
		s := connect(t, r)
		s.login()

		// Open.
		files := r.th.Filesystem()
		disk, err := files.ReadFile(r.th.Path("work/README.md"))
		require.NoError(t, err)
		require.Equal(t, readme, string(disk))
		resp, body := s.get(t, "/files/README.md", true)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Contains(t, body, ">\n"+html.EscapeString(string(disk))+"</textarea>")

		// Save, on the base of the bytes on disk.
		sum := sha256.Sum256(disk)

		var form bytes.Buffer
		mw := multipart.NewWriter(&form)
		require.NoError(t, mw.WriteField("content", saved))
		require.NoError(t, mw.WriteField("base", hex.EncodeToString(sum[:])))
		require.NoError(t, mw.WriteField("view", "dev"))
		require.NoError(t, mw.Close())
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, s.url("/files/README.md"), &form)
		require.NoError(t, err)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("HX-Request", "true")
		resp, body = s.do(t, req)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)

		disk, err = files.ReadFile(r.th.Path("work/README.md"))
		require.NoError(t, err)
		require.Equal(t, saved, string(disk))

		// Record.
		values := url.Values{"message": {message}, "view": {"dev"}, "path": {"README.md"}}
		req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, s.url("/changes"), strings.NewReader(values.Encode()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		resp, body = s.do(t, req)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Contains(t, body, `<div id="flash" hx-swap-oob="true" aria-live="polite"><p class="flash flash-ok" role="status">Recorded `+recordedHash()[:12]+` “`+message+`” on view dev (1 file) as golden</p></div>`)

		// The record names exactly README.md, is fenced on the status the
		// editor read (SD15), and names no identity (SD4).
		records := callsOf[*atomicpb.RecordRequest](r, "Record")
		require.Len(t, records, 1)
		rec := records[0]
		require.Equal(t, message, rec.GetMessage())
		require.Equal(t, []string{"README.md"}, rec.GetPaths())
		require.True(t, proto.Equal(hashOf([]byte(readme)), rec.GetExpected().GetMerkleRoot()), "expected %v", rec.GetExpected())
		require.Nil(t, rec.Author)
		require.Nil(t, rec.IdentityName)
		require.NotEmpty(t, rec.GetMeta().GetRequestId())

		// Push.
		values = url.Values{"view": {"dev"}}
		req, err = http.NewRequestWithContext(t.Context(), http.MethodPost, s.url("/push"), strings.NewReader(values.Encode()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		resp, body = s.do(t, req)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Contains(t, body, "Pushed view dev to origin as golden.")
		require.Contains(t, body, "Push complete: 1 changes stored, 1 views declared")

		pushes := callsOf[*atomicpb.PushChangesRequest](r, "PushChanges")
		require.Len(t, pushes, 1)
		push := pushes[0]
		require.Equal(t, "origin", push.GetRemote())
		require.Equal(t, "dev", push.GetFromView())
		require.Equal(t, "dev", push.GetToView())
		require.Equal(t, uint64(60), push.GetTimeoutSecs())
		require.Nil(t, push.Identity)
		require.Empty(t, push.AuthHeaders)
		require.Nil(t, push.RemoteUrl)

		r.stop(t)
		r.requireClosed(t)
	})
}

func TestServeBanners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.implementation = "0.23.0" },
		})
		r.listening(t)
		s := connect(t, r)
		s.login()

		resp, body := s.get(t, "/", false)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Equal(t, 1, strings.Count(body, `id="banner"`), "body: %s", body)
		m := bannerDiv.FindStringSubmatch(body)
		require.NotNil(t, m, "no #banner in %s", body)
		banner := m[1]
		require.Equal(t, 1, strings.Count(banner, `<p class="warning">atomic 0.23.0 is untested; this editor is tested with atomic 0.22.x</p>`), "banner: %s", banner)
		require.Equal(t, 1, strings.Count(banner, "is untested"), "banner: %s", banner)
		require.Equal(t, 1, strings.Count(body, "is untested"), "body: %s", body)
		// The page has no no-identity banner: the sidecar owns the identity
		// (sidecar design §4.6).
		require.NotContains(t, body, "No Atomic identity", "body: %s", body)
		require.NotContains(t, body, "no-identity", "body: %s", body)

		r.stop(t)
	})
}

// TestServeUnspecifiedAddr is SD14: listening on 0.0.0.0, the link names
// 127.0.0.1, the certificate names localhost and 127.0.0.1 only, and the
// host check accepts what it accepts on the default address.
func TestServeUnspecifiedAddr(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{env: map[string]string{
			"DOCEDIT_ADDR":                   "0.0.0.0:8443",
			"DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "true",
		}})
		r.listening(t)

		link, _ := printed(t, r)
		require.Equal(t, "127.0.0.1:8443", link.Host)

		s := connect(t, r)
		require.Equal(t, []string{"localhost"}, s.leaf.DNSNames)
		require.Len(t, s.leaf.IPAddresses, 1)
		require.True(t, s.leaf.IPAddresses[0].Equal(net.IPv4(127, 0, 0, 1)), "IP SAN %v", s.leaf.IPAddresses[0])
		s.login()

		for host, want := range map[string]int{
			"127.0.0.1:8443":   http.StatusOK,
			"localhost:8443":   http.StatusOK,
			"[::1]:8443":       http.StatusOK,
			"0.0.0.0:8443":     http.StatusMisdirectedRequest,
			"192.168.1.2:8443": http.StatusMisdirectedRequest,
			"127.0.0.1:9000":   http.StatusMisdirectedRequest,
		} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.url("/"), nil)
			require.NoError(t, err)
			req.Host = host
			resp, body := s.do(t, req)
			require.Equal(t, want, resp.StatusCode, "Host %s: %s", host, body)
		}

		r.stop(t)
	})
}
