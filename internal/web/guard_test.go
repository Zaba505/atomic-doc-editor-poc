package web_test

import (
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

// noSession is the session's 403 advice.
const noSession = "open the link printed in the terminal where atomic-doc-editor is running"

const csp = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// tokenQuery is the query of the link printed in the terminal.
func tokenQuery() string {
	return "token=" + web.TokenText(testToken)
}

// withoutCookie is r with no cookies.
func withoutCookie(r *http.Request) *http.Request {
	r.Header.Del("Cookie")
	return r
}

func requireSecurityHeaders(t *testing.T, h http.Header, msg string) {
	t.Helper()
	require.Equal(t, []string{csp}, h.Values("Content-Security-Policy"), msg)
	require.Equal(t, []string{"nosniff"}, h.Values("X-Content-Type-Options"), msg)
	require.Equal(t, []string{"no-referrer"}, h.Values("Referrer-Policy"), msg)
}

func TestTokenText(t *testing.T) {
	t.Parallel()
	require.Equal(t, hex.EncodeToString(testToken), web.TokenText(testToken))
	tok := make([]byte, 32)
	for i := range tok {
		tok[i] = byte(0xF0 + i%16)
	}
	text := web.TokenText(tok)
	require.Len(t, text, 64)
	require.Equal(t, strings.ToLower(text), text)
}

func TestNewChecksPortAndToken(t *testing.T) {
	t.Parallel()

	for _, port := range []string{"", "0", "65536", "99999", "-1", "+8443", "08443", " 8443", "8443 ", "0x20FB", "port", "84.43"} {
		o := options(&fakeEditor{})
		o.Port = port
		h, err := web.New(setup(), o)
		require.Nil(t, h, "%q", port)
		require.ErrorIs(t, err, web.ErrInvalidOptions, "%q", port)
		require.Contains(t, err.Error(), "Options.Port", "%q", port)
		require.NotContains(t, err.Error(), "Options.Token", "%q", port)
	}
	for _, port := range []string{"1", "443", "8443", "65535"} {
		o := options(&fakeEditor{})
		o.Port = port
		_, err := web.New(setup(), o)
		require.NoError(t, err, "%q", port)
	}

	for _, n := range []int{0, 16, 31, 33, 64} {
		o := options(&fakeEditor{})
		o.Token = make([]byte, n)
		if n == 0 {
			o.Token = nil
		}
		h, err := web.New(setup(), o)
		require.Nil(t, h, n)
		require.ErrorIs(t, err, web.ErrInvalidOptions, n)
		require.Contains(t, err.Error(), "Options.Token", n)
		require.NotContains(t, err.Error(), "Options.Port", n)
	}
}

func TestOnlyHost(t *testing.T) {
	t.Parallel()

	pass := []string{"127.0.0.1:8443", "localhost:8443", "LOCALHOST:8443", "LocalHost:8443", "[::1]:8443", "127.0.0.2:8443"}
	refuse := []string{
		"evil.example:8443", "localhost.evil.example:8443", "127.0.0.1:9999", "127.0.0.1", "10.0.0.1:8443", "",
		"localhost", "[::1]", "[127.0.0.1]:8443", "::1:8443", "[::1%25lo]:8443", "localhoſt:8443", "127.0.0.1:08443",
		"0.0.0.0:8443", "[::]:8443",
	}

	for _, host := range pass {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		r := newRequest(t, http.MethodGet, "/", nil)
		r.Host = host
		require.Equal(t, http.StatusOK, send(t, h, r).Code, host)
		r = newRequest(t, http.MethodPost, "/", nil)
		r.Host = host
		require.Equal(t, http.StatusMethodNotAllowed, send(t, h, r).Code, host)
		require.Equal(t, 1, ed.treeCalls(), host)
	}

	for _, host := range refuse {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			// With a valid cookie.
			r := newRequest(t, method, "/", nil)
			r.Host = host
			w := send(t, h, r)
			require.Equal(t, http.StatusMisdirectedRequest, w.Code, method+" "+host)

			// With a valid token and no cookie.
			r = withoutCookie(newRequest(t, method, "/?"+tokenQuery(), nil))
			r.Host = host
			w = send(t, h, r)
			require.Equal(t, http.StatusMisdirectedRequest, w.Code, method+" "+host)
			require.Empty(t, w.Header().Values("Set-Cookie"), method+" "+host)
			require.NotContains(t, w.Body.String(), web.TokenText(testToken))
		}
		require.Zero(t, ed.treeCalls(), host)
	}
}

func TestSessionExchange(t *testing.T) {
	t.Parallel()

	t.Run("sets the cookie and redirects without the token", func(t *testing.T) {
		t.Parallel()
		ed := &fakeEditor{}
		h := newSite(t, ed)
		cases := map[string]string{
			"/?" + tokenQuery():                         "/",
			"/files/a.md?" + tokenQuery() + "&x=1":      "/files/a.md?x=1",
			"/files/a.md?x=1&" + tokenQuery() + "&y=%2": "/files/a.md?x=1&y=%2",
			"/tree?" + tokenQuery() + "&all=true":       "/tree?all=true",
		}
		for target, want := range cases {
			w := send(t, h, withoutCookie(newRequest(t, http.MethodGet, target, nil)))
			require.Equal(t, http.StatusSeeOther, w.Code, target)
			require.Equal(t, want, w.Header().Get("Location"), target)
			require.NotContains(t, w.Header().Get("Location"), web.TokenText(testToken), target)
			require.Empty(t, w.Body.String(), target)

			sc := w.Header().Values("Set-Cookie")
			require.Len(t, sc, 1, target)
			c, err := http.ParseSetCookie(sc[0])
			require.NoError(t, err)
			require.Equal(t, "__Host-docedit-8443", c.Name)
			require.Equal(t, web.TokenText(testToken), c.Value)
			require.Equal(t, "/", c.Path)
			require.True(t, c.Secure)
			require.True(t, c.HttpOnly)
			require.Equal(t, http.SameSiteStrictMode, c.SameSite)
			require.Empty(t, c.Domain)
			require.True(t, c.Expires.IsZero())
			require.Zero(t, c.MaxAge)
			for _, attr := range []string{"Domain", "Expires", "Max-Age"} {
				require.NotContains(t, sc[0], attr)
			}
		}
		require.Zero(t, ed.treeCalls())
	})

	t.Run("the exchange also runs with a cookie", func(t *testing.T) {
		t.Parallel()
		w := serve(t, newSite(t, &fakeEditor{}), http.MethodGet, "/?"+tokenQuery(), nil)
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/", w.Header().Get("Location"))
	})

	t.Run("a path cannot redirect to another host", func(t *testing.T) {
		t.Parallel()
		w := send(t, newSite(t, &fakeEditor{}), withoutCookie(newRequest(t, http.MethodGet, "//evil.example/x?"+tokenQuery(), nil)))
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/evil.example/x", w.Header().Get("Location"))
	})

	t.Run("a wrong, repeated or misplaced token without a cookie is 403", func(t *testing.T) {
		t.Parallel()
		ed := &fakeEditor{}
		h := newSite(t, ed)
		wrong := make([]byte, 32)
		for _, c := range []struct{ method, target string }{
			{http.MethodGet, "/?token=" + web.TokenText(wrong)},
			{http.MethodGet, "/?token=" + web.TokenText(testToken)[:63]},
			{http.MethodGet, "/?token="},
			{http.MethodGet, "/?" + tokenQuery() + "&" + tokenQuery()},
			{http.MethodGet, "/?TOKEN=" + web.TokenText(testToken)},
			{http.MethodHead, "/?" + tokenQuery()},
			{http.MethodPost, "/?" + tokenQuery()},
		} {
			w := send(t, h, withoutCookie(newRequest(t, c.method, c.target, nil)))
			require.Equal(t, http.StatusForbidden, w.Code, c.method+" "+c.target)
			require.Empty(t, w.Header().Values("Set-Cookie"), c.target)
			require.Empty(t, w.Header().Get("Location"), c.target)
		}
		require.Zero(t, ed.treeCalls())
	})

	t.Run("a wrong token with a cookie passes through", func(t *testing.T) {
		t.Parallel()
		w := serve(t, newSite(t, &fakeEditor{}), http.MethodGet, "/?token=nope", nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Empty(t, w.Header().Values("Set-Cookie"))
	})
}

func TestSessionRequired(t *testing.T) {
	t.Parallel()

	cookies := map[string]*http.Cookie{
		"missing":      nil,
		"wrong value":  {Name: "__Host-docedit-8443", Value: web.TokenText(make([]byte, 32))},
		"another port": {Name: "__Host-docedit-9999", Value: web.TokenText(testToken)},
		"no prefix":    {Name: "docedit-8443", Value: web.TokenText(testToken)},
	}
	for name, cookie := range cookies {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		for _, c := range []struct {
			method, target string
			htmx           bool
		}{
			{http.MethodGet, "/", false},
			{http.MethodPost, "/", true},
			{http.MethodGet, "/static/app.js", false},
		} {
			msg := name + ": " + c.method + " " + c.target
			r := withoutCookie(newRequest(t, c.method, c.target, nil))
			if cookie != nil {
				r.AddCookie(cookie)
			}
			w := send(t, h, r)
			require.Equal(t, http.StatusForbidden, w.Code, msg)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"), msg)
			body := w.Body.String()
			require.Contains(t, body, noSession, msg)
			require.NotContains(t, body, web.TokenText(testToken), msg)
			if c.htmx {
				require.Equal(t, "#flash", w.Header().Get("HX-Retarget"), msg)
				require.NotContains(t, body, "<html", msg)
			} else {
				require.Empty(t, w.Header().Get("HX-Retarget"), msg)
				require.Contains(t, body, "<html", msg)
			}
		}
		require.Zero(t, ed.treeCalls(), name)
	}
}

func TestCrossOrigin(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})

	w := serve(t, h, http.MethodPost, "/", map[string]string{"Sec-Fetch-Site": "cross-site"})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
	requireSecurityHeaders(t, w.Header(), "cross-origin 403")
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Contains(t, w.Body.String(), "Forbidden")
	require.NotContains(t, w.Body.String(), noSession)

	// An Origin of another host is refused too.
	r := newRequest(t, http.MethodPost, "/", nil)
	r.Header.Del("Sec-Fetch-Site")
	r.Header.Set("Origin", "https://evil.example")
	require.Equal(t, http.StatusForbidden, send(t, h, r).Code)

	// Without a cookie the session refuses it first.
	w = send(t, h, withoutCookie(newRequest(t, http.MethodPost, "/", map[string]string{"Sec-Fetch-Site": "cross-site"})))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), noSession)
}

func TestHTMXRequired(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		r := newRequest(t, method, "/", nil)
		r.Header.Del("HX-Request")
		w := send(t, h, r)
		require.Equal(t, http.StatusBadRequest, w.Code, method)
		require.Contains(t, w.Body.String(), "<html", method)
		requireSecurityHeaders(t, w.Header(), method)

		for _, v := range []string{"TRUE", "1", "false", " true"} {
			w := serve(t, h, method, "/", map[string]string{"HX-Request": v})
			require.Equal(t, http.StatusBadRequest, w.Code, method+" "+v)
		}
	}

	// With the header, POST / reaches the Site, which serves no POST /.
	w := serve(t, h, http.MethodPost, "/", nil)
	require.Equal(t, http.StatusMethodNotAllowed, w.Code)

	// GET and HEAD don't need it.
	require.Equal(t, http.StatusOK, serve(t, h, http.MethodGet, "/", nil).Code)
	require.Equal(t, http.StatusOK, serve(t, h, http.MethodHead, "/static/app.css", nil).Code)
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{tree: sampleTree(t)})

	cases := []struct {
		name, method, target string
		headers              map[string]string
		status               int
		cache                string
	}{
		{"page", http.MethodGet, "/", nil, http.StatusOK, "no-store"},
		{"fragment", http.MethodGet, "/tree", htmx, http.StatusOK, "no-store"},
		{"static file", http.MethodGet, "/static/app.js", nil, http.StatusOK, "no-cache"},
		{"error page", http.MethodGet, "/nope", nil, http.StatusNotFound, "no-store"},
		{"error fragment", http.MethodGet, "/nope", htmx, http.StatusNotFound, "no-store"},
		{"wrong method", http.MethodPost, "/", nil, http.StatusMethodNotAllowed, "no-store"},
	}
	for _, c := range cases {
		w := serve(t, h, c.method, c.target, c.headers)
		require.Equal(t, c.status, w.Code, c.name)
		requireSecurityHeaders(t, w.Header(), c.name)
		require.Equal(t, c.cache, w.Header().Get("Cache-Control"), c.name)
	}
}
