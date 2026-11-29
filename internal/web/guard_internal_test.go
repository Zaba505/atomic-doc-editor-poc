package web

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/hypermedia"
	"github.com/z5labs/humus/telemetry"
)

// guardedStub is guard around a Site whose POST / reads its form with
// hypermedia.ReadForm, for a run with maxFileBytes. ran reports whether the
// stub's handler ran.
func guardedStub(t *testing.T, maxFileBytes int64) (h http.Handler, ran func() bool) {
	t.Helper()
	calls := make(chan struct{}, 16)
	site, err := hypermedia.NewSite(&humus.Setup{Telemetry: telemetry.Noop()}, ErrorPage, []hypermedia.Route{
		hypermedia.NewRoute(http.MethodPost, Home, func(w http.ResponseWriter, r *http.Request) error {
			calls <- struct{}{}
			if _, err := hypermedia.ReadForm(r); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		}),
	})
	require.NoError(t, err)
	o := Options{Port: "8443", Token: make([]byte, tokenLen), MaxFileBytes: maxFileBytes}
	return guard(o, site), func() bool { return len(calls) > 0 }
}

// record sends r through h and returns the response, which never carries
// Strict-Transport-Security (design §8.1).
func record(t *testing.T, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Empty(t, w.Header().Values("Strict-Transport-Security"))
	return w
}

// post is a form POST of body to /, as the editor's page sends it.
func post(t *testing.T, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	r.Host = "127.0.0.1:8443"
	r.AddCookie(&http.Cookie{Name: cookieName("8443"), Value: TokenText(make([]byte, tokenLen))})
	r.Header.Set("HX-Request", "true")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestBodyLimit(t *testing.T) {
	t.Parallel()
	const maxFileBytes = 1024
	limit := bodyLimit(maxFileBytes)
	require.Equal(t, int64(2*1024+64<<10), limit)

	t.Run("a body at the limit is read", func(t *testing.T) {
		t.Parallel()
		h, ran := guardedStub(t, maxFileBytes)
		w := record(t, h, post(t, "content="+strings.Repeat("a", int(limit)-len("content="))))
		require.Equal(t, http.StatusNoContent, w.Code)
		require.True(t, ran())
	})

	t.Run("a body over the limit is 413", func(t *testing.T) {
		t.Parallel()
		h, ran := guardedStub(t, maxFileBytes)
		w := record(t, h, post(t, "content="+strings.Repeat("a", int(limit))))
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.Contains(t, w.Body.String(), "Request Entity Too Large")
		require.Equal(t, contentSecurityPolicy, w.Header().Get("Content-Security-Policy"))
		require.True(t, ran())
	})

	t.Run("the limit saturates", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, int64(math.MaxInt64), bodyLimit(math.MaxInt64))
		require.Equal(t, int64(math.MaxInt64), bodyLimit(math.MaxInt64/2))
	})
}

func TestGuardStopsBeforeTheStub(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		mutate  func(*http.Request)
		status  int
		session bool // the session's 403, with its advice
	}{
		{"foreign host", func(r *http.Request) { r.Host = "evil.example:8443" }, http.StatusMisdirectedRequest, false},
		{"no session", func(r *http.Request) { r.Header.Del("Cookie") }, http.StatusForbidden, true},
		{"cross-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden, false},
		{"not htmx", func(r *http.Request) { r.Header.Del("HX-Request") }, http.StatusBadRequest, false},
	} {
		h, ran := guardedStub(t, 1024)
		r := post(t, "content=x")
		c.mutate(r)
		w := record(t, h, r)
		require.Equal(t, c.status, w.Code, c.name)
		require.Equal(t, c.session, strings.Contains(w.Body.String(), noSessionMessage), c.name)
		require.False(t, ran(), c.name)
	}
	h, ran := guardedStub(t, 1024)
	require.Equal(t, http.StatusNoContent, record(t, h, post(t, "content=x")).Code)
	require.True(t, ran())
}

// TestDeclinedTokenStripped checks that a token the exchange declines,
// on a request with a valid cookie, never reaches the inner handler.
func TestDeclinedTokenStripped(t *testing.T) {
	t.Parallel()
	type seen struct{ query, requestURI string }
	got := make(chan seen, 1)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.URL.RawQuery, r.RequestURI}
		w.WriteHeader(http.StatusNoContent)
	})
	tok := make([]byte, tokenLen)
	h := guard(Options{Port: "8443", Token: tok, MaxFileBytes: 1024}, inner)
	text := TokenText(tok)

	for _, c := range []struct{ method, target, query string }{
		{http.MethodGet, "/a?token=" + text + "&token=" + text + "&x=1", "x=1"},
		{http.MethodHead, "/a?x=1&token=" + text, "x=1"},
		{http.MethodPost, "/a?token=" + text, ""},
		{http.MethodGet, "/a?token=nope&y=2", "y=2"},
		{http.MethodGet, "/a?tok%65n=" + text + "&token", ""},
		{http.MethodGet, "/a?x=1", "x=1"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), c.method, c.target, nil)
		r.Host = "127.0.0.1:8443"
		r.AddCookie(&http.Cookie{Name: cookieName("8443"), Value: text})
		r.Header.Set("HX-Request", "true")
		w := record(t, h, r)
		require.Equal(t, http.StatusNoContent, w.Code, c.target)
		s := <-got
		require.Equal(t, c.query, s.query, c.target)
		require.NotContains(t, s.requestURI, "token", c.target)
		want := "/a"
		if c.query != "" {
			want += "?" + c.query
		}
		require.Equal(t, want, s.requestURI, c.target)
	}
}

func TestErrorPageSession(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	require.NoError(t, ErrorPage(w, r, &hypermedia.RequestError{Status: http.StatusForbidden, Err: errNoSession}))
	require.Empty(t, w.Header().Values("Strict-Transport-Security"))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), noSessionMessage)

	// Any other 403 doesn't give the advice.
	w = httptest.NewRecorder()
	require.NoError(t, ErrorPage(w, r, &hypermedia.RequestError{Status: http.StatusForbidden, Err: errCrossOrigin}))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.NotContains(t, w.Body.String(), noSessionMessage)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}
