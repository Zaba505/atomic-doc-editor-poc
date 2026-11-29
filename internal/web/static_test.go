package web_test

import (
	"crypto/sha512"
	"encoding/base64"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

func TestStaticFiles(t *testing.T) {
	t.Parallel()
	var names []string
	err := fs.WalkDir(web.StaticFiles(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"htmx.min.js", "app.js", "app.css"}, names)
}

// TestVendoredHTMX checks that the embedded htmx is the pinned 2.0.11
// release, offline.
func TestVendoredHTMX(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(web.StaticFiles(), "htmx.min.js")
	require.NoError(t, err)
	require.Len(t, b, 52182)
	sum := sha512.Sum512(b)
	require.Equal(t, "sha512-YdHy6FzjD4qoyI/yWGIbsKnJHe98r96np9XeYp3ovFL+0sNP/NbDrYlSLDr5a6Ndi5sRi9GgJj+suE7yLeUMNQ==", "sha512-"+base64.StdEncoding.EncodeToString(sum[:]))
	require.Contains(t, string(b), `version:"2.0.11"`)
}

func TestAppJS(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(web.StaticFiles(), "app.js")
	require.NoError(t, err)
	src := string(b)
	for _, banned := range []string{"eval(", "new Function", "setTimeout(\"", "setTimeout('", "setInterval(\"", "setInterval('"} {
		require.NotContains(t, src, banned)
	}
	// B's tracking and its guards (design §5.3). B never leaves the page,
	// so the script makes no request of its own.
	for _, want := range []string{`"input"`, `"htmx:afterSwap"`, `"data-buffer"`, `"htmx:confirm"`, `detail.verb === "put"`, "evt.preventDefault()", "window.confirm(", "detail.issueRequest(true)", `"beforeunload"`, "evt.metaKey", ".requestSubmit("} {
		require.Contains(t, src, want)
	}
	for _, banned := range []string{"fetch(", "XMLHttpRequest", "sendBeacon", "localStorage", "sessionStorage", "htmx.ajax"} {
		require.NotContains(t, src, banned)
	}
}

func TestStaticRoute(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})

	cases := map[string]string{
		"/static/htmx.min.js": "text/javascript",
		"/static/app.js":      "text/javascript",
		"/static/app.css":     "text/css",
	}
	for target, ct := range cases {
		w := serve(t, h, http.MethodGet, target, nil)
		require.Equal(t, http.StatusOK, w.Code, target)
		require.Equal(t, "no-cache", w.Header().Get("Cache-Control"), target)
		require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), ct), target)
	}

	b, err := fs.ReadFile(web.StaticFiles(), "htmx.min.js")
	require.NoError(t, err)
	require.Equal(t, b, serve(t, h, http.MethodGet, "/static/htmx.min.js", nil).Body.Bytes())

	head := serve(t, h, http.MethodHead, "/static/app.css", nil)
	require.Equal(t, http.StatusOK, head.Code)
	require.Empty(t, head.Body.Bytes())

	for _, target := range []string{"/static/nope.js", "/static/", "/static/a/b.js"} {
		w := serve(t, h, http.MethodGet, target, nil)
		require.Equal(t, http.StatusNotFound, w.Code, target)
		// The 404 is ErrorPage's HTML, not a static file.
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"), target)
	}
}
