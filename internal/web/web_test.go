package web_test

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/hypermedia"
	"github.com/z5labs/humus/telemetry"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The service is the Editor the program wires in.
var _ web.Editor = (*editor.Service)(nil)

// fakeEditor answers each Editor method with fixed results, and records
// each call under a mutex.
type fakeEditor struct {
	tree editor.TreeView
	err  error

	open    editor.OpenFile
	openErr error
	saved   editor.OpenFile
	saveErr error

	changes    editor.ChangesView
	changesErr error
	recorded   editor.Recorded
	recordErr  error

	overview    editor.Overview
	overviewErr error
	switched    editor.Switched
	switchErr   error
	created     editor.CreatedView
	createErr   error

	plan    editor.PushPlan
	planErr error
	pushed  editor.Pushed
	pushErr error

	mu          sync.Mutex
	calls       int
	opened      []workspace.Path
	saveCalls   []editor.SaveRequest
	changeCalls int
	recordCalls []editor.RecordRequest
	overviews   []bool
	switchCalls []editor.SwitchRequest
	createCalls []editor.CreateViewRequest
	planCalls   int
	pushCalls   []editor.PushRequest
}

func (f *fakeEditor) Tree(context.Context) (editor.TreeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.tree, f.err
}

func (f *fakeEditor) Open(_ context.Context, p workspace.Path) (editor.OpenFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, p)
	return f.open, f.openErr
}

func (f *fakeEditor) Save(_ context.Context, req editor.SaveRequest) (editor.OpenFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls = append(f.saveCalls, req)
	return f.saved, f.saveErr
}

func (f *fakeEditor) Changes(context.Context) (editor.ChangesView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changeCalls++
	return f.changes, f.changesErr
}

func (f *fakeEditor) Record(_ context.Context, req editor.RecordRequest) (editor.Recorded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCalls = append(f.recordCalls, req)
	return f.recorded, f.recordErr
}

func (f *fakeEditor) Overview(_ context.Context, allViews bool) (editor.Overview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overviews = append(f.overviews, allViews)
	o := f.overview
	o.AllViews = allViews
	return o, f.overviewErr
}

func (f *fakeEditor) SwitchView(_ context.Context, req editor.SwitchRequest) (editor.Switched, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switchCalls = append(f.switchCalls, req)
	return f.switched, f.switchErr
}

func (f *fakeEditor) CreateView(_ context.Context, req editor.CreateViewRequest) (editor.CreatedView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls = append(f.createCalls, req)
	return f.created, f.createErr
}

func (f *fakeEditor) PushPlan(context.Context) (editor.PushPlan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planCalls++
	return f.plan, f.planErr
}

func (f *fakeEditor) Push(_ context.Context, req editor.PushRequest) (editor.Pushed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushCalls = append(f.pushCalls, req)
	return f.pushed, f.pushErr
}

func (f *fakeEditor) pushPlans() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.planCalls
}

func (f *fakeEditor) pushes() []editor.PushRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pushCalls)
}

func (f *fakeEditor) overviewCalls() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.overviews)
}

func (f *fakeEditor) switches() []editor.SwitchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.switchCalls)
}

func (f *fakeEditor) creates() []editor.CreateViewRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.createCalls)
}

func (f *fakeEditor) changesCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.changeCalls
}

func (f *fakeEditor) records() []editor.RecordRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recordCalls)
}

func (f *fakeEditor) treeCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeEditor) openCalls() []workspace.Path {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opened)
}

func (f *fakeEditor) saves() []editor.SaveRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.saveCalls)
}

func setup() *humus.Setup {
	return &humus.Setup{Telemetry: telemetry.Noop()}
}

// testToken is the fixed session token of every Site the tests build.
var testToken = []byte("0123456789abcdefghijklmnopqrstuv")

// testPort is the listen port of every Site the tests build.
const testPort = "8443"

// testHost is the Host header of the requests the editor's own page sends.
const testHost = "127.0.0.1:" + testPort

// sessionCookie is the session cookie the exchange sets for testToken.
func sessionCookie() *http.Cookie {
	return &http.Cookie{Name: "__Host-docedit-" + testPort, Value: web.TokenText(testToken)}
}

func options(e web.Editor) web.Options {
	return web.Options{
		Editor:       e,
		Port:         testPort,
		Token:        testToken,
		MaxFileBytes: 1 << 20,
		Project:      "https://tenant.atomic.storage/workspaces/ws/projects/p",
		WorkDir:      "/home/u/work",
		Warnings:     []string{"atomic 0.23.0 is untested; <b>expect</b> trouble"},
	}
}

func mustPath(t *testing.T, s string) workspace.Path {
	t.Helper()
	p, err := workspace.ParsePath(s)
	require.NoError(t, err)
	return p
}

// sampleTree is a small working copy: a root file, a directory with a file
// whose name needs escaping, and badges.
func sampleTree(t *testing.T) editor.TreeView {
	t.Helper()
	return editor.TreeView{Entries: []editor.TreeEntry{
		{Path: mustPath(t, "README.md"), Badge: "M"},
		{Path: mustPath(t, "docs"), Dir: true},
		{Path: mustPath(t, "docs/a b#1.md"), Badge: "?"},
		{Path: mustPath(t, "docs/c.md"), Badge: "C"},
		{Path: mustPath(t, "docs/d.md"), Badge: "A"},
		{Path: mustPath(t, "docs/t.md"), Badge: "T"},
		{Path: mustPath(t, "docs/p.md"), Badge: "P"},
		{Path: mustPath(t, "LICENSE")},
	}}
}

func newSite(t *testing.T, e web.Editor) http.Handler {
	t.Helper()
	h, err := web.New(setup(), options(e))
	require.NoError(t, err)
	return h
}

// serve sends one request through h, as the editor's own page sends it
// (see newRequest), with headers set on top, and returns the response.
func serve(t *testing.T, h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, newRequest(t, method, target, headers))
}

// newRequest is a request as the editor's own page sends it: to testHost,
// with the session cookie and, unless it is a GET or HEAD, HX-Request: true
// and Sec-Fetch-Site: same-origin. headers are set on top.
func newRequest(t *testing.T, method, target string, headers map[string]string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	r.Host = testHost
	r.AddCookie(sessionCookie())
	if method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("HX-Request", "true")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

// send sends r through h and returns the response, which never carries
// Strict-Transport-Security (design §8.1).
func send(t *testing.T, h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Empty(t, w.Header().Values("Strict-Transport-Security"), r.Method+" "+r.URL.String())
	return w
}

var htmx = map[string]string{"HX-Request": "true"}

func isFullPage(body string) bool {
	return strings.Contains(body, "<html") && strings.Contains(body, `<body hx-history="false">`)
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("reports every problem at once", func(t *testing.T) {
		t.Parallel()
		h, err := web.New(nil, web.Options{MaxFileBytes: -1})
		require.Nil(t, h)
		require.ErrorIs(t, err, web.ErrNoSetup)
		require.ErrorIs(t, err, web.ErrInvalidOptions)
		for _, want := range []string{"Setup is nil", "Options.Editor", "Options.Port", "Options.Token", "Options.MaxFileBytes", "Options.Project", "Options.WorkDir"} {
			require.Contains(t, err.Error(), want)
		}
	})

	t.Run("a zero MaxFileBytes is refused", func(t *testing.T) {
		t.Parallel()
		o := options(&fakeEditor{})
		o.MaxFileBytes = 0
		_, err := web.New(setup(), o)
		require.ErrorIs(t, err, web.ErrInvalidOptions)
		require.Contains(t, err.Error(), "MaxFileBytes")
		require.NotContains(t, err.Error(), "Editor")
	})

	t.Run("Warnings may be empty", func(t *testing.T) {
		t.Parallel()
		o := options(&fakeEditor{})
		o.Warnings = nil
		h, err := web.New(setup(), o)
		require.NoError(t, err)
		require.NotNil(t, h)
	})
}

func TestPaths(t *testing.T) {
	t.Parallel()
	cases := map[string]hypermedia.Path{
		"/":                 web.Home,
		"/files/{path...}":  web.File,
		"/tree":             web.TreePath,
		"/changes":          web.Changes,
		"/views":            web.Views,
		"/views/current":    web.CurrentView,
		"/push":             web.Push,
		"/static/{file...}": web.Static,
	}
	for want, p := range cases {
		require.Equal(t, want, p.String())
	}
	require.Equal(t, "/files/docs/a%20b%231.md", web.File.URL(hypermedia.Arg(web.FilePath, "docs/a b#1.md")).String())
	require.Equal(t, "/views?all=true", web.Views.URL().With(web.AllViews, true).String())
	require.Equal(t, "/?switched=main&closed=a.md", web.Home.URL().With(web.Switched, "main").With(web.Closed, "a.md").String())
}

func TestFragmentRule(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{tree: sampleTree(t)}
	h := newSite(t, ed)

	cases := []struct {
		name     string
		target   string
		headers  map[string]string
		fragment bool
	}{
		{"tree with htmx", "/tree", htmx, true},
		{"tree without htmx", "/tree", nil, false},
		{"tree restoring history", "/tree", map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}, false},
		{"home with htmx", "/", htmx, false},
		{"home without htmx", "/", nil, false},
	}
	for _, c := range cases {
		w := serve(t, h, http.MethodGet, c.target, c.headers)
		require.Equal(t, http.StatusOK, w.Code, c.name)
		require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), c.name)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request", c.name)
		body := w.Body.String()
		if c.fragment {
			require.False(t, isFullPage(body), c.name)
			require.True(t, strings.HasPrefix(body, `<nav id="tree"`), c.name)
		} else {
			require.True(t, isFullPage(body), c.name)
			require.Contains(t, body, `id="tree"`, c.name)
		}
	}
	require.Equal(t, len(cases), ed.treeCalls())

	// GET /tree without htmx is the same full page as GET /.
	require.Equal(t, serve(t, h, http.MethodGet, "/", nil).Body.String(), serve(t, h, http.MethodGet, "/tree", nil).Body.String())
}

func TestWrongMethods(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})
	for _, c := range []struct{ method, target string }{
		{http.MethodPost, "/tree"},
		{http.MethodDelete, "/"},
	} {
		w := serve(t, h, c.method, c.target, nil)
		require.Equal(t, http.StatusMethodNotAllowed, w.Code, c.method+" "+c.target)
		require.Equal(t, "GET, HEAD", w.Header().Get("Allow"), c.method+" "+c.target)
	}
}

func TestUnservedPaths(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})
	for _, target := range []string{"/views/nope", "/nope"} {
		w := serve(t, h, http.MethodGet, target, nil)
		require.Equal(t, http.StatusNotFound, w.Code, target)
	}
}

// fileLink matches one file link of the tree, capturing its attributes.
var fileLink = regexp.MustCompile(`<a class="file" ([^>]*)>([^<]*)</a>`)

func TestTree(t *testing.T) {
	t.Parallel()
	tv := sampleTree(t)
	tv.Truncated = true
	h := newSite(t, &fakeEditor{tree: tv})
	body := serve(t, h, http.MethodGet, "/tree", htmx).Body.String()

	t.Run("the root carries its trigger", func(t *testing.T) {
		require.True(t, strings.HasPrefix(body, `<nav id="tree" hx-get="/tree" hx-trigger="tree-changed from:body" hx-swap="outerHTML"`))
	})

	t.Run("file links", func(t *testing.T) {
		links := fileLink.FindAllStringSubmatch(body, -1)
		require.Len(t, links, 7)
		var found bool
		for _, l := range links {
			attrs := l[1]
			require.Contains(t, attrs, `hx-target="#editor"`)
			require.Contains(t, attrs, `hx-swap="innerHTML"`)
			require.Contains(t, attrs, `hx-replace-url="true"`)
			if l[2] == "a b#1.md" {
				found = true
				require.Contains(t, attrs, `href="/files/docs/a%20b%231.md"`)
				require.Contains(t, attrs, `hx-get="/files/docs/a%20b%231.md"`)
			}
		}
		require.True(t, found)
		require.NotContains(t, body, "hx-push-url")
	})

	t.Run("directories are labels, not links", func(t *testing.T) {
		require.Contains(t, body, `<span class="dir" title="docs">docs/</span>`)
		require.NotContains(t, body, `href="/files/docs"`)
		require.NotContains(t, body, `href="/files/docs/"`)
	})

	t.Run("badges", func(t *testing.T) {
		badges := map[string]string{"README.md": "M", "a b#1.md": "?", "c.md": "C", "d.md": "A", "t.md": "T", "p.md": "P"}
		for name, b := range badges {
			require.Regexp(t, `>`+regexp.QuoteMeta(name)+`</a> <span class="badge" title="[^"]+">`+regexp.QuoteMeta(b)+`</span>`, body, name)
		}
		require.Regexp(t, `>LICENSE</a></li>`, body)
		require.Equal(t, len(badges), strings.Count(body, `class="badge"`))
	})

	t.Run("a truncated listing shows the notice", func(t *testing.T) {
		require.Contains(t, body, `class="notice"`)
		require.Contains(t, body, "incomplete")
	})

	t.Run("a complete listing shows no notice", func(t *testing.T) {
		h := newSite(t, &fakeEditor{tree: sampleTree(t)})
		body := serve(t, h, http.MethodGet, "/tree", htmx).Body.String()
		require.NotContains(t, body, `class="notice"`)
	})

	t.Run("an empty working copy", func(t *testing.T) {
		h := newSite(t, &fakeEditor{})
		body := serve(t, h, http.MethodGet, "/tree", htmx).Body.String()
		require.Contains(t, body, "No files.")
	})
}

var (
	htmxConfigMeta = regexp.MustCompile(`<meta name="htmx-config" content="([^"]*)">`)
	scriptTag      = regexp.MustCompile(`<script\b[^>]*>`)
	inlineAttr     = regexp.MustCompile(`(?i)\s(style|on[a-z]+)\s*=`)
)

func TestLayout(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{tree: sampleTree(t), overview: sampleOverview()})
	body := serve(t, h, http.MethodGet, "/", nil).Body.String()

	m := htmxConfigMeta.FindStringSubmatch(body)
	require.NotNil(t, m)
	require.Equal(t, `{"allowEval":false,"includeIndicatorStyles":false,"historyCacheSize":0,"responseHandling":[{"code":"204","swap":false},{"code":"[23]..","swap":true},{"code":"409","swap":true},{"code":"422","swap":true},{"code":"[45]..","swap":true,"error":true}]}`, html.UnescapeString(m[1]))

	require.Contains(t, body, `<body hx-history="false">`)
	require.Contains(t, body, `<script src="/static/htmx.min.js">`)
	require.Contains(t, body, `<script src="/static/app.js" defer>`)
	require.Contains(t, body, `<link rel="stylesheet" href="/static/app.css">`)

	require.Contains(t, body, "https://tenant.atomic.storage/workspaces/ws/projects/p")
	require.Contains(t, body, "/home/u/work")
	require.Contains(t, body, `<div id="banner"><p class="warning">atomic 0.23.0 is untested; &lt;b&gt;expect&lt;/b&gt; trouble</p></div>`)
	require.NotContains(t, body, "<b>")
	require.Contains(t, body, `<div id="flash" aria-live="polite"></div>`)
	require.Contains(t, body, `<nav id="tree"`)
	require.Regexp(t, `<section id="editor"><p class="hint">[^<]*open[^<]*</p></section>`, body)
	require.Contains(t, body, `<section id="changes" hx-get="/changes"`)
	require.Equal(t, 1, strings.Count(body, `id="changes"`))
	require.Contains(t, body, `<div id="dialog"></div>`)

	require.NotContains(t, body, "<style")
	for _, tag := range scriptTag.FindAllString(body, -1) {
		require.Contains(t, tag, " src=", tag)
	}
	require.Len(t, scriptTag.FindAllString(body, -1), 2)
	require.Nil(t, inlineAttr.FindAllString(body, -1))
}

func TestTreeRefusal(t *testing.T) {
	t.Parallel()
	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		ref := &editor.Refusal{Reason: reason, Message: "busy with record; try again"}
		h := newSite(t, &fakeEditor{err: ref})

		t.Run(reason.String()+" for htmx", func(t *testing.T) {
			w := serve(t, h, http.MethodGet, "/tree", htmx)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			body := w.Body.String()
			require.Contains(t, body, "busy with record; try again")
			require.NotContains(t, body, "<html")
		})

		t.Run(reason.String()+" without htmx", func(t *testing.T) {
			restore := map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}
			for _, c := range []struct {
				target  string
				headers map[string]string
			}{{"/", nil}, {"/tree", nil}, {"/tree", restore}} {
				w := serve(t, h, http.MethodGet, c.target, c.headers)
				require.Equal(t, http.StatusServiceUnavailable, w.Code)
				require.Empty(t, w.Header().Get("HX-Retarget"))
				body := w.Body.String()
				require.Contains(t, body, "<html")
				require.Contains(t, body, "busy with record; try again")
				require.Contains(t, body, `href="/"`)
			}
		})
	}

	t.Run("another refusal goes to the ErrorPage", func(t *testing.T) {
		h := newSite(t, &fakeEditor{err: &editor.Refusal{Reason: editor.ViewChanged, Message: "secret message"}})
		w := serve(t, h, http.MethodGet, "/tree", htmx)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.NotContains(t, w.Body.String(), "secret message")
	})

	t.Run("a plain error goes to the ErrorPage", func(t *testing.T) {
		h := newSite(t, &fakeEditor{err: errors.New("disk on fire")})
		w := serve(t, h, http.MethodGet, "/", nil)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Contains(t, w.Body.String(), "this is likely an editor bug; see the server log")
		require.NotContains(t, w.Body.String(), "disk on fire")
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
	})
}

// TestEditingModeSetupRoutes is the setup pages once the editor runs
// (sidecar design §12.8): each sends the browser to the editor, with
// HX-Redirect for htmx and a 303 otherwise.
func TestEditingModeSetupRoutes(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})
	for _, c := range []struct{ method, target string }{
		{http.MethodGet, "/setup"},
		{http.MethodGet, "/setup?workspace=docs"},
		{http.MethodGet, "/setup/projects?workspace=docs"},
		{http.MethodGet, "/setup/views?workspace=docs&project=handbook"},
		{http.MethodGet, "/setup/status"},
		{http.MethodPost, "/setup/clone"},
	} {
		name := c.method + " " + c.target
		w := serve(t, h, c.method, c.target, nil)
		if c.method == http.MethodGet {
			require.Equal(t, http.StatusSeeOther, w.Code, name)
			require.Equal(t, "/", w.Header().Get("Location"), name)
		} else {
			// Every change comes from htmx, so it gets HX-Redirect.
			require.Equal(t, http.StatusOK, w.Code, name)
			require.Equal(t, "/", w.Header().Get("HX-Redirect"), name)
		}

		w = serve(t, h, c.method, c.target, htmx)
		require.Equal(t, http.StatusOK, w.Code, name)
		require.Equal(t, "/", w.Header().Get("HX-Redirect"), name)
		require.Empty(t, w.Header().Get("Location"), name)
	}
}
