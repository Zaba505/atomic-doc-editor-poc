package web_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

// errorPage calls web.ErrorPage directly, as the Site would.
func errorPage(t *testing.T, err error, hx bool) *httptest.ResponseRecorder {
	t.Helper()
	if hx {
		return errorPageWith(t, err, map[string]string{"HX-Request": "true"})
	}
	return errorPageWith(t, err, nil)
}

// errorPageWith calls web.ErrorPage with a request carrying headers.
func errorPageWith(t *testing.T, err error, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/files/secret.md", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	require.NoError(t, web.ErrorPage(w, r, err))
	return w
}

func TestErrorPage(t *testing.T) {
	t.Parallel()

	t.Run("a RequestError for htmx is a retargeted fragment", func(t *testing.T) {
		t.Parallel()
		w := errorPage(t, &hypermedia.RequestError{Status: http.StatusNotFound, Param: "path", Err: errors.New("workspace: hidden path .git")}, true)
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
		body := w.Body.String()
		require.NotContains(t, body, "<html")
		require.Contains(t, body, "Not Found")
		require.NotContains(t, body, "hidden")
		require.NotContains(t, body, ".git")
	})

	t.Run("a RequestError without htmx is a full page", func(t *testing.T) {
		t.Parallel()
		w := errorPage(t, &hypermedia.RequestError{Status: http.StatusNotFound, Err: errors.New("workspace: hidden path .git")}, false)
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Empty(t, w.Header().Get("HX-Retarget"))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.Contains(t, body, "<html")
		require.Contains(t, body, "Not Found")
		require.Contains(t, body, `<a href="/">`)
		require.NotContains(t, body, "hidden")
		require.NotContains(t, body, "this is likely an editor bug")
	})

	t.Run("a history restore gets the full page", func(t *testing.T) {
		t.Parallel()
		w := errorPageWith(t, &hypermedia.RequestError{Status: http.StatusNotFound}, map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"})
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Empty(t, w.Header().Get("HX-Retarget"))
		require.Empty(t, w.Header().Get("HX-Reswap"))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		require.Contains(t, w.Body.String(), "<html")
	})

	t.Run("a wrapped RequestError keeps its status", func(t *testing.T) {
		t.Parallel()
		w := errorPage(t, fmt.Errorf("wrapped: %w", &hypermedia.RequestError{Status: http.StatusMethodNotAllowed}), false)
		require.Equal(t, http.StatusMethodNotAllowed, w.Code)
		require.Contains(t, w.Body.String(), "Method Not Allowed")
	})

	t.Run("a wrapped repo.Error shows atomic's words, escaped", func(t *testing.T) {
		t.Parallel()
		atomicErr := &repo.Error{
			Op:      "record",
			Kind:    repo.Internal,
			Message: "bad <script>alert(1)</script> thing",
			Stages:  []string{"Failed to fetch remote metadata", "stage <two>"},
			Hint:    "run atomic <doctor>",
			Exit:    1,
		}
		for _, hx := range []bool{true, false} {
			w := errorPage(t, fmt.Errorf("editor: record: %w", atomicErr), hx)
			require.Equal(t, http.StatusInternalServerError, w.Code)
			body := w.Body.String()
			require.NotContains(t, body, "<script>")
			require.Contains(t, body, "bad &lt;script&gt;alert(1)&lt;/script&gt; thing")
			require.Contains(t, body, "Failed to fetch remote metadata")
			require.Contains(t, body, "stage &lt;two&gt;")
			require.Contains(t, body, "run atomic &lt;doctor&gt;")
			require.Contains(t, body, "this is likely an editor bug; see the server log")
			require.Equal(t, hx, w.Header().Get("HX-Retarget") == "#flash")
		}
	})

	t.Run("advice by kind", func(t *testing.T) {
		t.Parallel()
		cases := map[repo.Kind]string{
			repo.CLIMissing:      "atomic not found on PATH; install atomic 0.22.x or set DOCEDIT_ATOMIC",
			repo.Timeout:         "atomic took longer than its time limit; try again",
			repo.Locked:          "this is likely an editor bug; see the server log",
			repo.IdentityMissing: "atomic has no identity to sign with. The sidecar&#39;s identity must be registered with atomic.storage; ATOMICD_IDENTITY picks which identity the sidecar uses.",
		}
		for kind, want := range cases {
			w := errorPage(t, &repo.Error{Op: "status", Kind: kind}, false)
			require.Equal(t, http.StatusInternalServerError, w.Code, kind.String())
			require.Contains(t, w.Body.String(), want, kind.String())
		}
		w := errorPage(t, &repo.Error{Op: "record", Kind: repo.IdentityMissing}, false)
		require.NotContains(t, w.Body.String(), "atomic identity", "no advice to run atomic's identity commands")
		require.NotContains(t, w.Body.String(), "editor bug")
	})

	t.Run("a plain error's text never appears", func(t *testing.T) {
		t.Parallel()
		for _, hx := range []bool{true, false} {
			w := errorPage(t, errors.New("open /home/u/secret: permission denied"), hx)
			require.Equal(t, http.StatusInternalServerError, w.Code)
			body := w.Body.String()
			require.NotContains(t, body, "secret")
			require.NotContains(t, body, "permission denied")
			require.Contains(t, body, "this is likely an editor bug; see the server log")
			require.Contains(t, body, "Internal Server Error")
		}
	})
}
