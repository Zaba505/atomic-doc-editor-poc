package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/hypermedia"
	"github.com/z5labs/humus/telemetry"
)

// TestServeStaticNotFound checks that a directory and a missing name are
// each a 404 RequestError for the "file" parameter, through a Site whose
// ErrorPage captures the error.
func TestServeStaticNotFound(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"sub/x.js": {Data: []byte("x")},
		"a.js":     {Data: []byte("a")},
	}
	errs := make(chan error, 1)
	capture := func(w http.ResponseWriter, r *http.Request, err error) error {
		errs <- err
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	site, err := hypermedia.NewSite(&humus.Setup{Telemetry: telemetry.Noop()}, capture, []hypermedia.Route{
		hypermedia.NewRoute(http.MethodGet, Static, serveStatic(fsys)),
	})
	require.NoError(t, err)

	for _, target := range []string{"/static/sub", "/static/missing.js"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		site.ServeHTTP(w, r)
		require.Equal(t, http.StatusNotFound, w.Code, target)
		require.Empty(t, w.Header().Get("Cache-Control"), target)

		got := <-errs
		var reqErr *hypermedia.RequestError
		require.True(t, errors.As(got, &reqErr), target)
		require.Equal(t, http.StatusNotFound, reqErr.Status, target)
		require.Equal(t, "file", reqErr.Param, target)
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/static/a.js", nil)
	w := httptest.NewRecorder()
	site.ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
	require.Equal(t, "text/javascript; charset=utf-8", w.Header().Get("Content-Type"))
	require.Equal(t, "a", w.Body.String())
}
