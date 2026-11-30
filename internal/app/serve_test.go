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

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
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

// noIdentityBanner is #23's no-identity text as the page renders it.
const noIdentityBanner = `<p class="no-identity" role="note">No Atomic identity: recording and pushing are disabled. Create one with <code>atomic identity new &lt;name&gt; --email &lt;email&gt; --set-default</code> and register it with <code>atomic identity register https://atomic.storage</code>.</p>`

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
	require.Equal(t, r.addr, link.Host)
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
	return "https://" + s.run.addr + target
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

// The atomic calls the serving tests add to the startup's, with the output
// atomic 0.22.1 gives.

// readmeStatusStep is status with README.md modified.
func readmeStatusStep(th *humustest.Host) atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "status", "--json"},
		Result: atomiccli.Result{Stdout: []byte(`{
  "schema_version": 1,
  "repository_root": "` + th.Path("work") + `",
  "view": "dev",
  "state": "LOSEUDDI5RFQNDGHMGN6AAGPYIQTPCC4GIZYWAWGBSHUHTP3D6HA",
  "clean": false,
  "needs_reindex": false,
  "stale_index_count": 0,
  "entries": [
    {
      "path": "README.md",
      "status": "modified",
      "code": "M",
      "details": null
    }
  ]
}
`)},
	}
}

// trackedStep is log answering that README.md has a change.
func trackedStep() atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "log", "--format=json", "--all", "--path=README.md"},
		Result: atomiccli.Result{Stdout: []byte(`[
  {
    "sequence": 1,
    "hash": "5CG7BQZXBGXB4ZWWB4F7HCSXMNQP2HYJ7X6VUIJJ3W4SJ2EDNYLA",
    "state": "G3IPDFV4YS3KGK23ROF6IDLP5FSMAF7KHURMIHUUVM4FZNJ4BYXQ",
    "message": "golden sample",
    "authors": [
      {
        "name": "golden",
        "email": "golden@example.invalid"
      }
    ],
    "timestamp": "2026-11-30T00:42:52.162952315+00:00",
    "is_tagged": false
  }
]
`)},
	}
}

// recordedHash is the hash of the change the record step makes.
const recordedHash = "WQ7MKD3UFPV2HOAJ5NIZ4XB6GLRTYC2SEW3KJD7PQMVHU5LNAXFA"

// recordSteps are record and the change read that follows it.
func recordSteps(message string) []atomicclitest.Step {
	return []atomicclitest.Step{
		{
			Args: []string{"--no-color", "record", "--identity=golden", "--message=" + message, "--", "README.md"},
			Result: atomiccli.Result{Stdout: []byte("[dev 3/" + recordedHash[:12] + "] " + message + "\n" +
				" 1 file changed, +2 vertices, ~0 edges, 14 bytes\n" +
				" 1 line (+1 -0 ~0)\n" +
				" 2 tokens (+2 -0 ~0)\n" +
				" README.md\n")},
		},
		{
			Args: []string{"--no-color", "change", "--format=json", "--", recordedHash[:12]},
			Result: atomiccli.Result{Stdout: []byte(`{
  "hash": "` + recordedHash + `",
  "message": "` + message + `",
  "authors": [
    {
      "name": "golden",
      "email": "golden@example.invalid"
    }
  ],
  "timestamp": "2000-01-01T00:00:00+00:00",
  "dependencies": [],
  "hunks": [
    {
      "hunk_type": "Edit",
      "path": "README.md"
    }
  ],
  "has_provenance": false
}`)},
		},
	}
}

// requireRecordCall requires that the script was asked to record exactly
// README.md with message, signed by whoami's identity.
func requireRecordCall(t *testing.T, r *serviceRun, message string) {
	t.Helper()
	var records [][]string
	for _, c := range r.script.Calls() {
		if len(c.Args) > 1 && c.Args[1] == "record" {
			records = append(records, c.Args[1:])
		}
	}
	require.Equal(t, [][]string{{"record", "--identity=golden", "--message=" + message, "--", "README.md"}}, records)
}

func TestServeLinkAndCertificate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
			},
		})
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
		r.done(t)
	})
}

func TestServeSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append(append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...),
					// GET / with the cookie: the tree, the changes panel and
					// the overview.
					statusStep(th),
					statusStep(th), whoamiStep(),
					statusStep(th), viewsStep(th), whoamiStep(),
				)
			},
		})
		r.listening(t)
		s := connect(t, r)

		resp, body := s.get(t, "/", false)
		require.Equal(t, http.StatusForbidden, resp.StatusCode, "body: %s", body)
		require.Len(t, r.script.Calls(), 1+len(verifySteps(r.th)), "a request without the session reached atomic")

		s.login()
		resp, body = s.get(t, "/", false)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Equal(t, "HTTP/2.0", resp.Proto)
		require.Contains(t, body, `<div id="banner">`)

		r.stop(t)
		r.done(t)
	})
}

func TestServeOpenSaveRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			saved   = "# p\n\nEdited in the browser.\n"
			message = "edit the readme"
		)
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				steps := append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
				// GET /files/README.md: status, and log, since a clean
				// file has no entry.
				steps = append(steps, statusStep(th), trackedStep())
				// PUT /files/README.md: status and log before the write,
				// status after it.
				steps = append(steps, statusStep(th), trackedStep(), readmeStatusStep(th))
				// POST /changes: status and identity, the record, then the
				// fresh panel's status and identity.
				steps = append(steps, readmeStatusStep(th), whoamiStep())
				steps = append(steps, recordSteps(message)...)
				return append(steps, statusStep(th), whoamiStep())
			},
		})
		r.listening(t)
		s := connect(t, r)
		s.login()

		// Open.
		files := r.th.Filesystem()
		disk, err := files.ReadFile(r.th.Path("work/README.md"))
		require.NoError(t, err)
		require.NotEmpty(t, disk)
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
		require.Contains(t, body, `<div id="flash" hx-swap-oob="true" aria-live="polite"><p class="flash flash-ok" role="status">Recorded `+recordedHash[:12]+` “`+message+`” on view dev (1 file) as golden</p></div>`)
		requireRecordCall(t, r, message)

		r.stop(t)
		r.done(t)
	})
}

func TestServeBanners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return []atomicclitest.Step{
					versionStep("atomic 0.23.0"),
					statusStep(th), remotesStep(), viewsStep(th),
					noWhoamiStep(),
					// GET /: the tree, the changes panel and the overview.
					statusStep(th),
					statusStep(th), noWhoamiStep(),
					statusStep(th), viewsStep(th), noWhoamiStep(),
				}
			},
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
		require.Equal(t, 1, strings.Count(banner, noIdentityBanner), "banner: %s", banner)
		require.Equal(t, 1, strings.Count(banner, "No Atomic identity"), "banner: %s", banner)
		require.Equal(t, 1, strings.Count(banner, "is untested"), "banner: %s", banner)
		require.Equal(t, 1, strings.Count(body, "is untested"), "body: %s", body)
		require.Equal(t, 1, strings.Count(body, "No Atomic identity"), "body: %s", body)

		r.stop(t)
		r.done(t)
	})
}
