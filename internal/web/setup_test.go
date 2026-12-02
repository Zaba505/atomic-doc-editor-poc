package web_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/humustest"
	"github.com/z5labs/humus/hypermedia"
	"go.opentelemetry.io/otel/attribute"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	sidecar "github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

// The client is the SetupClient the program wires in.
var _ web.SetupClient = (*atomicrpc.Client)(nil)

// fakeSetup answers each SetupClient call with fixed results, records each
// call and whether it had a deadline, and stands in for the ready function.
// StartClone moves the state to Cloning when it succeeds, as atomicd does.
// Everything is guarded by mu.
type fakeSetup struct {
	mu sync.Mutex

	state    sidecar.State
	stateErr error

	server        sidecar.Server
	workspaces    []sidecar.Workspace
	workspacesErr error

	projects    []sidecar.Project
	projectsErr error

	views    []sidecar.RemoteView
	viewsErr error

	startErr error

	readyErr error

	calls      []string // "SetupState", "Workspaces", "Projects ws", "RemoteViews ws/p", "StartClone ws/p/v"
	noDeadline []string // the calls that had no deadline
	readies    int
}

func (f *fakeSetup) record(ctx context.Context, call string) {
	f.calls = append(f.calls, call)
	if _, ok := ctx.Deadline(); !ok {
		f.noDeadline = append(f.noDeadline, call)
	}
}

func (f *fakeSetup) SetupState(ctx context.Context) (sidecar.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "SetupState")
	return f.state, f.stateErr
}

func (f *fakeSetup) Workspaces(ctx context.Context) (sidecar.Server, []sidecar.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "Workspaces")
	return f.server, slices.Clone(f.workspaces), f.workspacesErr
}

func (f *fakeSetup) Projects(ctx context.Context, ws string) ([]sidecar.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "Projects "+ws)
	return slices.Clone(f.projects), f.projectsErr
}

func (f *fakeSetup) RemoteViews(ctx context.Context, ws, p string) (repo.ProjectURL, []sidecar.RemoteView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "RemoteViews "+ws+"/"+p)
	return repo.ProjectURL{}, slices.Clone(f.views), f.viewsErr
}

func (f *fakeSetup) StartClone(ctx context.Context, ws, p, view string) (sidecar.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(ctx, "StartClone "+ws+"/"+p+"/"+view)
	if f.startErr != nil {
		return sidecar.State{}, f.startErr
	}
	f.state = sidecar.State{
		Phase:       sidecar.Cloning,
		WorkingCopy: "/work",
		Choice:      &sidecar.Choice{Workspace: ws, Project: p, View: view},
	}
	return f.state, nil
}

func (f *fakeSetup) ready(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readies++
	return f.readyErr
}

func (f *fakeSetup) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeSetup) undeadlined() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.noDeadline)
}

func (f *fakeSetup) readyCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readies
}

// unconfigured is a sidecar with no working copy, one workspace of each
// kind, two projects and three views of the first one.
func unconfigured() *fakeSetup {
	return &fakeSetup{
		state:  sidecar.State{Phase: sidecar.Unconfigured, WorkingCopy: "/work"},
		server: sidecar.Server{URL: "https://atomic.storage", Org: "acme", Identity: "ed"},
		workspaces: []sidecar.Workspace{
			{Slug: "docs", Name: "Documentation", Visibility: "private"},
			{Slug: "eng", Name: "Engineering", Visibility: "public"},
		},
		projects: []sidecar.Project{
			{Slug: "handbook", Name: "Handbook", DefaultView: "main", Visibility: "private"},
			{Slug: "notes", Name: "Notes", DefaultView: "dev", Visibility: "private"},
		},
		views: []sidecar.RemoteView{
			{Name: "dev", Scope: "shared", Parent: "main", ChangeCount: 1},
			{Name: "main", Scope: "shared", ChangeCount: 12},
			{Name: "wip", Scope: "draft", Parent: "dev", ChangeCount: 3},
		},
	}
}

func setupOptions(f *fakeSetup) web.SetupOptions {
	return web.SetupOptions{
		Client:       f,
		Ready:        f.ready,
		RPCTimeout:   time.Minute,
		Port:         testPort,
		Token:        testToken,
		MaxFileBytes: 1 << 20,
	}
}

func newSetupSite(t *testing.T, f *fakeSetup) http.Handler {
	t.Helper()
	h, err := web.NewSetup(setup(), setupOptions(f))
	require.NoError(t, err)
	return h
}

// postClone sends POST /setup/clone with fields, urlencoded, as htmx sends
// the clone form, with headers set on top.
func postClone(t *testing.T, h http.Handler, fields []field, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	v := url.Values{}
	for _, f := range fields {
		v.Add(f.name, f.value)
	}
	body := v.Encode()
	r := newRequest(t, http.MethodPost, "/setup/clone", headers)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ContentLength = int64(len(body))
	r.Body = io.NopCloser(strings.NewReader(body))
	return send(t, h, r)
}

// cloneFields are the clone form's fields for ws, p and view.
func cloneFields(ws, p, view string) []field {
	return []field{{"workspace", ws}, {"project", p}, {"view", view}}
}

// radio matches one radio button of the views fragment, capturing its
// value, whether it is checked, and its label.
var radio = regexp.MustCompile(`<label class="view-choice"><input type="radio" name="view" value="([^"]*)" required( checked)?> ([^<]*)<span`)

// radios maps each radio button of body to its label, trimmed, and says
// which ones are checked.
func radios(body string) (labels map[string]string, checked []string) {
	labels = make(map[string]string)
	for _, m := range radio.FindAllStringSubmatch(body, -1) {
		labels[m[1]] = strings.TrimSpace(m[3])
		if m[2] != "" {
			checked = append(checked, m[1])
		}
	}
	return labels, checked
}

func setupErr(reason sidecar.Reason, message string) error {
	return &sidecar.Error{Op: "test", Reason: reason, Message: message}
}

func TestNewSetup(t *testing.T) {
	t.Parallel()

	t.Run("reports every problem at once", func(t *testing.T) {
		t.Parallel()
		h, err := web.NewSetup(nil, web.SetupOptions{RPCTimeout: -1, MaxFileBytes: -1})
		require.Nil(t, h)
		require.ErrorIs(t, err, web.ErrNoSetup)
		require.ErrorIs(t, err, web.ErrInvalidOptions)
		for _, want := range []string{"Setup is nil", "SetupOptions.Client", "SetupOptions.Ready", "SetupOptions.RPCTimeout", "SetupOptions.Port", "SetupOptions.Token", "SetupOptions.MaxFileBytes"} {
			require.Contains(t, err.Error(), want)
		}
	})

	t.Run("each zero field is refused alone", func(t *testing.T) {
		t.Parallel()
		for name, clear := range map[string]func(*web.SetupOptions){
			"Client":       func(o *web.SetupOptions) { o.Client = nil },
			"Ready":        func(o *web.SetupOptions) { o.Ready = nil },
			"RPCTimeout":   func(o *web.SetupOptions) { o.RPCTimeout = 0 },
			"Port":         func(o *web.SetupOptions) { o.Port = "08443" },
			"Token":        func(o *web.SetupOptions) { o.Token = make([]byte, 31) },
			"MaxFileBytes": func(o *web.SetupOptions) { o.MaxFileBytes = 0 },
		} {
			o := setupOptions(unconfigured())
			clear(&o)
			h, err := web.NewSetup(setup(), o)
			require.Nil(t, h, name)
			require.ErrorIs(t, err, web.ErrInvalidOptions, name)
			require.Contains(t, err.Error(), "SetupOptions."+name, name)
			require.Equal(t, 1, strings.Count(err.Error(), "SetupOptions."), name)
		}
	})
}

func TestSetupClientInterface(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[web.SetupClient]()
	var methods []string
	for i := range typ.NumMethod() {
		methods = append(methods, typ.Method(i).Name)
	}
	require.Equal(t, []string{"Projects", "RemoteViews", "SetupState", "StartClone", "Workspaces"}, methods)
}

func TestSetupPaths(t *testing.T) {
	t.Parallel()
	cases := map[string]hypermedia.Path{
		"/setup":          web.SetupHome,
		"/setup/projects": web.SetupProjects,
		"/setup/views":    web.SetupViews,
		"/setup/clone":    web.SetupClone,
		"/setup/status":   web.SetupStatus,
	}
	for want, p := range cases {
		require.Equal(t, want, p.String())
	}
}

func TestSetupFieldRules(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 101)
	view256 := strings.Repeat("v", 256)
	euro86 := strings.Repeat("€", 86) // 86 characters, 258 bytes

	for _, target := range []string{
		"/setup?workspace=.",
		"/setup?workspace=..",
		"/setup?workspace=a%2Fb",
		"/setup?workspace=a%20b",
		"/setup?workspace=a%3Fb",
		"/setup?workspace=a%25b",
		"/setup?workspace=a@b",
		"/setup?workspace=caf%C3%A9",
		"/setup?workspace=" + long,
		"/setup?workspace=a&workspace=b",
		"/setup?project=p",
		"/setup?workspace=w&project=..",
		"/setup?workspace=w&view=v",
		"/setup?workspace=w&project=p&view=" + view256,
		"/setup?workspace=w&project=p&view=" + url.QueryEscape(euro86),
		"/setup?workspace=w&project=p&view=a%01b",
		"/setup?workspace=w&project=p&view=a%7Fb",
		"/setup?workspace=w&project=p&view=%FF",
		"/setup/projects",
		"/setup/projects?workspace=",
		"/setup/projects?workspace=.",
		"/setup/projects?workspace=a&workspace=b",
		"/setup/views?workspace=w",
		"/setup/views?project=p",
		"/setup/views?workspace=w&project=a%2Fb",
		"/setup/status?view=v",
		"/setup/status?workspace=w&project=p&view=" + view256,
	} {
		for _, headers := range []map[string]string{nil, htmx} {
			f := unconfigured()
			w := serve(t, newSetupSite(t, f), http.MethodGet, target, headers)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, target)
			require.Empty(t, f.callLog(), target)
		}
	}

	for name, fields := range map[string][]field{
		"no workspace":        {{"project", "p"}, {"view", "v"}},
		"no project":          {{"workspace", "w"}, {"view", "v"}},
		"no view":             {{"workspace", "w"}, {"project", "p"}},
		"empty view":          cloneFields("w", "p", ""),
		"two workspaces":      append(cloneFields("w", "p", "v"), field{"workspace", "x"}),
		"two views":           append(cloneFields("w", "p", "v"), field{"view", "x"}),
		"dot workspace":       cloneFields(".", "p", "v"),
		"dot-dot project":     cloneFields("w", "..", "v"),
		"slash in project":    cloneFields("w", "a/b", "v"),
		"long workspace":      cloneFields(long, "p", "v"),
		"long view":           cloneFields("w", "p", view256),
		"long view in bytes":  cloneFields("w", "p", euro86),
		"control in view":     cloneFields("w", "p", "a\nb"),
		"not UTF-8 view":      cloneFields("w", "p", "\xff"),
		"unicode in projects": cloneFields("w", "café", "v"),
	} {
		f := unconfigured()
		w := postClone(t, newSetupSite(t, f), fields, nil)
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, name)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"), name)
		require.Empty(t, f.callLog(), name)
	}

	// The longest values the rules allow are sent on unchanged.
	f := unconfigured()
	h := newSetupSite(t, f)
	slug := strings.Repeat("a", 100)
	view := strings.Repeat("€", 85) // 255 bytes
	w := postClone(t, h, cloneFields(slug, "A.b_c-9", view), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"StartClone " + slug + "/A.b_c-9/" + view}, f.callLog())
}

func TestSetupWrongMethods(t *testing.T) {
	t.Parallel()
	f := unconfigured()
	h := newSetupSite(t, f)
	for _, c := range []struct{ method, target, allow string }{
		{http.MethodPost, "/setup", "GET, HEAD"},
		{http.MethodPut, "/setup/projects?workspace=w", "GET, HEAD"},
		{http.MethodDelete, "/setup/views?workspace=w&project=p", "GET, HEAD"},
		{http.MethodPost, "/setup/status", "GET, HEAD"},
		{http.MethodGet, "/setup/clone", "POST"},
		{http.MethodPut, "/setup/clone", "POST"},
	} {
		w := serve(t, h, c.method, c.target, nil)
		require.Equal(t, http.StatusMethodNotAllowed, w.Code, c.method+" "+c.target)
		require.Equal(t, c.allow, w.Header().Get("Allow"), c.method+" "+c.target)
	}
	require.Empty(t, f.callLog())
	require.Zero(t, f.readyCalls())
}

func TestSetupFragmentRule(t *testing.T) {
	t.Parallel()
	restore := map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}
	cases := []struct {
		target, prefix string
		state          sidecar.State
	}{
		{"/setup/projects?workspace=docs", `<section id="projects"`, sidecar.State{Phase: sidecar.Unconfigured}},
		{"/setup/views?workspace=docs&project=handbook", `<section id="views"`, sidecar.State{Phase: sidecar.Unconfigured}},
		{"/setup/status", `<section id="progress"`, sidecar.State{Phase: sidecar.Cloning}},
	}
	for _, c := range cases {
		for _, headers := range []map[string]string{htmx, nil, restore} {
			f := unconfigured()
			f.state = c.state
			w := serve(t, newSetupSite(t, f), http.MethodGet, c.target, headers)
			require.Equal(t, http.StatusOK, w.Code, c.target)
			require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), c.target)
			require.Contains(t, w.Header().Values("Vary"), "HX-Request", c.target)
			body := w.Body.String()
			if headers["HX-Request"] == "true" && headers["HX-History-Restore-Request"] == "" {
				require.False(t, isFullPage(body), c.target)
				require.True(t, strings.HasPrefix(body, c.prefix), c.target+": "+body)
			} else {
				require.True(t, isFullPage(body), c.target)
				require.Contains(t, body, `<main id="setup">`, c.target)
				require.Contains(t, body, c.prefix, c.target)
			}
		}
	}

	// GET /setup is always the full page.
	for _, headers := range []map[string]string{htmx, nil} {
		w := serve(t, newSetupSite(t, unconfigured()), http.MethodGet, "/setup", headers)
		require.Equal(t, http.StatusOK, w.Code)
		require.True(t, isFullPage(w.Body.String()))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
	}
}

func TestSetupGuards(t *testing.T) {
	t.Parallel()
	gets := []string{"/setup", "/setup/projects?workspace=docs", "/setup/views?workspace=docs&project=handbook", "/setup/status"}

	t.Run("every route needs the session", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		for _, target := range gets {
			w := send(t, h, withoutCookie(newRequest(t, http.MethodGet, target, nil)))
			require.Equal(t, http.StatusForbidden, w.Code, target)
			require.Contains(t, w.Body.String(), noSession, target)
		}
		w := send(t, h, withoutCookie(newRequest(t, http.MethodPost, "/setup/clone", nil)))
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Empty(t, f.callLog())
	})

	t.Run("the token sets the session", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		w := send(t, h, withoutCookie(newRequest(t, http.MethodGet, "/setup?workspace=docs&"+tokenQuery(), nil)))
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/setup?workspace=docs", w.Header().Get("Location"))
		cookies := w.Result().Cookies()
		require.Len(t, cookies, 1)
		require.Equal(t, sessionCookie().Name, cookies[0].Name)
		require.Equal(t, sessionCookie().Value, cookies[0].Value)
		require.Empty(t, f.callLog())
	})

	t.Run("the host check", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		for _, target := range gets {
			r := newRequest(t, http.MethodGet, target, nil)
			r.Host = "evil.example:" + testPort
			require.Equal(t, http.StatusMisdirectedRequest, send(t, h, r).Code, target)
		}
		r := newRequest(t, http.MethodPost, "/setup/clone", nil)
		r.Host = "evil.example:" + testPort
		require.Equal(t, http.StatusMisdirectedRequest, send(t, h, r).Code)
		require.Empty(t, f.callLog())
	})

	t.Run("the clone needs htmx", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		v := url.Values{"workspace": {"docs"}, "project": {"handbook"}, "view": {"main"}}.Encode()
		r := newRequest(t, http.MethodPost, "/setup/clone", nil)
		r.Header.Del("HX-Request")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Body = io.NopCloser(strings.NewReader(v))
		w := send(t, h, r)
		require.Equal(t, http.StatusBadRequest, w.Code)
		requireSecurityHeaders(t, w.Header(), "POST without htmx")
		require.Empty(t, f.callLog())
	})

	t.Run("a cross-origin clone is refused", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		w := postClone(t, h, cloneFields("docs", "handbook", "main"), map[string]string{"Sec-Fetch-Site": "cross-site"})
		require.Equal(t, http.StatusForbidden, w.Code)
		require.NotContains(t, w.Body.String(), noSession)

		r := newRequest(t, http.MethodPost, "/setup/clone", nil)
		r.Header.Del("Sec-Fetch-Site")
		r.Header.Set("Origin", "https://evil.example")
		require.Equal(t, http.StatusForbidden, send(t, h, r).Code)
		require.Empty(t, f.callLog())
	})

	t.Run("the security headers and the static files", func(t *testing.T) {
		t.Parallel()
		h := newSetupSite(t, unconfigured())
		w := serve(t, h, http.MethodGet, "/setup", nil)
		requireSecurityHeaders(t, w.Header(), "GET /setup")
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, asset := range []string{"/static/app.css", "/static/htmx.min.js"} {
			require.Equal(t, http.StatusOK, serve(t, h, http.MethodGet, asset, nil).Code, asset)
			require.Contains(t, w.Body.String(), `"`+asset+`"`, asset)
		}
	})
}

func TestSetupPicker(t *testing.T) {
	t.Parallel()

	t.Run("the workspaces, after the last failure", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state.LastFailure = &sidecar.Failure{Reason: sidecar.Clone, Message: "materialize failed: disk full"}
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup", nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.Contains(t, body, "materialize failed: disk full")
		require.Less(t, strings.Index(body, "disk full"), strings.Index(body, `id="workspaces"`))
		require.Contains(t, body, `<a href="/setup?workspace=docs" hx-get="/setup/projects?workspace=docs" hx-target="#projects" hx-swap="outerHTML" hx-push-url="/setup?workspace=docs">Documentation</a>`)
		require.Contains(t, body, `<a href="/setup?workspace=eng" hx-get="/setup/projects?workspace=eng"`)
		require.Contains(t, body, `<section id="projects" class="setup-step"></section>`)
		require.NotContains(t, body, `hx-trigger`)
		require.Equal(t, []string{"SetupState", "Workspaces"}, f.callLog())
	})

	t.Run("a workspace's projects, by following a link", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup?workspace=docs", nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.Contains(t, body, `aria-current="true">Documentation</a>`)
		require.Contains(t, body, `<a href="/setup?workspace=docs&amp;project=handbook" hx-get="/setup/views?workspace=docs&amp;project=handbook" hx-target="#views" hx-swap="outerHTML"`)
		require.Contains(t, body, `<section id="views" class="setup-step"></section>`)
		require.Equal(t, []string{"SetupState", "Workspaces", "Projects docs"}, f.callLog())
	})

	t.Run("a project's views, by following a link", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup?workspace=docs&project=handbook", nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		labels, checked := radios(body)
		require.Equal(t, map[string]string{"dev": "dev", "main": "main (project default)", "wip": "wip"}, labels)
		require.Empty(t, checked)
		require.Contains(t, body, `hx-post="/setup/clone" hx-target="#setup"`)
		require.Contains(t, body, `<input type="hidden" name="workspace" value="docs">`)
		require.Contains(t, body, `<input type="hidden" name="project" value="handbook">`)
		require.Contains(t, body, `<button type="submit" class="clone">Clone</button>`)
		require.Equal(t, []string{"SetupState", "Workspaces", "Projects docs", "RemoteViews docs/handbook"}, f.callLog())
	})

	t.Run("the fragments", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		w := serve(t, h, http.MethodGet, "/setup/projects?workspace=eng", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), "Project in workspace eng")
		require.Contains(t, w.Body.String(), `hx-get="/setup/views?workspace=eng&amp;project=notes"`)
		require.Equal(t, []string{"Projects eng"}, f.callLog())

		w = serve(t, h, http.MethodGet, "/setup/views?workspace=eng&project=notes", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		labels, checked := radios(w.Body.String())
		require.Equal(t, "dev (project default)", labels["dev"])
		require.Equal(t, "main", labels["main"])
		require.Empty(t, checked)
		require.Equal(t, []string{"Projects eng", "Projects eng", "RemoteViews eng/notes"}, f.callLog())
	})

	t.Run("a view in the query is checked", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup?workspace=docs&project=handbook&view=wip", nil)
		_, checked := radios(w.Body.String())
		require.Equal(t, []string{"wip"}, checked)
	})
}

func TestSetupClone(t *testing.T) {
	t.Parallel()

	t.Run("starts the clone and polls", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "main"), nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.True(t, strings.HasPrefix(body, `<section id="progress" class="setup-progress" hx-get="/setup/status?workspace=docs&amp;project=handbook&amp;view=main" hx-trigger="every 2s" hx-target="#setup" hx-swap="innerHTML">`), body)
		require.Contains(t, body, "View <strong>main</strong> of project <strong>handbook</strong> in workspace <strong>docs</strong>")
		require.Equal(t, []string{"StartClone docs/handbook/main"}, f.callLog())
	})

	t.Run("SetupInProgress", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.startErr = setupErr(sidecar.SetupInProgress, "a clone is running")
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "main"), nil)
		require.Equal(t, http.StatusConflict, w.Code)
		require.Contains(t, w.Body.String(), `hx-trigger="every 2s"`)
		require.Contains(t, w.Body.String(), "A clone is already running.")
	})

	t.Run("AlreadyConfigured", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.startErr = setupErr(sidecar.AlreadyConfigured, "ready")
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "main"), nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "/", w.Header().Get("HX-Redirect"))
		require.Empty(t, w.Body.String())
	})

	t.Run("InvalidArgument", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.startErr = setupErr(sidecar.InvalidArgument, "view gone is not on the remote")
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "gone"), nil)
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.Contains(t, w.Body.String(), "view gone is not on the remote")
	})

	t.Run("Unavailable", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.startErr = setupErr(sidecar.Unavailable, "")
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "main"), nil)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Contains(t, w.Body.String(), "The sidecar isn&#39;t answering.")
		require.Contains(t, w.Body.String(), `href="/setup?workspace=docs&amp;project=handbook&amp;view=main">Retry</a>`)
	})

	t.Run("an error it doesn't explain is a 500", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.startErr = errors.New("boom")
		w := postClone(t, newSetupSite(t, f), cloneFields("docs", "handbook", "main"), nil)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
	})
}

func TestSetupStatus(t *testing.T) {
	t.Parallel()

	t.Run("Cloning shows the step and the counts", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{
			Phase:    sidecar.Cloning,
			Choice:   &sidecar.Choice{Workspace: "docs", Project: "handbook", View: "main"},
			Progress: &sidecar.Progress{Step: "applying changes", ChangesDone: 7, ChangesTotal: 12},
		}
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup/status?workspace=docs&project=handbook&view=main", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.Contains(t, body, `hx-trigger="every 2s"`)
		require.Contains(t, body, "applying changes")
		require.Contains(t, body, "7 of 12 changes")
		require.Zero(t, f.readyCalls())
	})

	t.Run("Ready runs the ready function, then redirects", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{Phase: sidecar.Ready}
		h := newSetupSite(t, f)
		w := serve(t, h, http.MethodGet, "/setup/status", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "/", w.Header().Get("HX-Redirect"))
		require.Equal(t, 1, f.readyCalls())

		// Without htmx, it is a 303.
		w = serve(t, h, http.MethodGet, "/setup/status", nil)
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/", w.Header().Get("Location"))
		require.Equal(t, 2, f.readyCalls())
	})

	t.Run("Ready with a ready function that fails", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{Phase: sidecar.Ready}
		f.readyErr = errors.New("verify: the contract version differs")
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup/status?workspace=docs&project=handbook&view=main", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Empty(t, w.Header().Get("HX-Redirect"))
		body := w.Body.String()
		require.Contains(t, body, "verify: the contract version differs")
		require.Contains(t, body, `href="/setup/status?workspace=docs&amp;project=handbook&amp;view=main">Retry</a>`)
		require.Contains(t, body, `hx-trigger="every 2s"`) // the next poll tries again
	})

	t.Run("Unconfigured shows the failure and the picker, and stops polling", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state.LastFailure = &sidecar.Failure{Reason: sidecar.NotFound, Message: "view wip was not found on https://atomic.storage"}
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup/status?workspace=docs&project=handbook&view=wip", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.NotContains(t, body, "hx-trigger")
		require.Contains(t, body, "view wip was not found on https://atomic.storage")
		require.Less(t, strings.Index(body, "was not found"), strings.Index(body, `id="workspaces"`))
		_, checked := radios(body)
		require.Equal(t, []string{"wip"}, checked)
		require.Zero(t, f.readyCalls())
	})
}

func TestSetupHomePhases(t *testing.T) {
	t.Parallel()

	t.Run("Cloning shows the progress panel", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{
			Phase:    sidecar.Cloning,
			Choice:   &sidecar.Choice{Workspace: "docs", Project: "handbook", View: "main"},
			Progress: &sidecar.Progress{Step: "pulling", ChangesDone: 0, ChangesTotal: 3},
		}
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup", nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.True(t, isFullPage(w.Body.String()))
		require.Contains(t, w.Body.String(), `<main id="setup"><section id="progress"`)
		require.Contains(t, w.Body.String(), "0 of 3 changes")
		require.Equal(t, []string{"SetupState"}, f.callLog())

		// Opened without the query, the panel still polls with the
		// sidecar's choice, so a failure can select it again.
		require.Contains(t, w.Body.String(), `hx-get="/setup/status?workspace=docs&amp;project=handbook&amp;view=main" hx-trigger="every 2s"`)
	})

	t.Run("a sidecar choice that breaks the rules isn't polled with", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{
			Phase:  sidecar.Cloning,
			Choice: &sidecar.Choice{Workspace: "a/b", Project: "handbook", View: "main"},
		}
		w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup?workspace=docs&project=handbook&view=dev", nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), `hx-get="/setup/status?workspace=docs&amp;project=handbook&amp;view=dev" hx-trigger="every 2s"`)
	})

	t.Run("Ready runs the ready function, then answers 303 to the editor", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{Phase: sidecar.Ready}
		h := newSetupSite(t, f)
		w := serve(t, h, http.MethodGet, "/setup", nil)
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/", w.Header().Get("Location"))
		require.Equal(t, 1, f.readyCalls())

		// GET /setup is a page even for htmx, so it is a 303 there too.
		w = serve(t, h, http.MethodGet, "/setup", htmx)
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/", w.Header().Get("Location"))
		require.Empty(t, w.Header().Get("HX-Redirect"))
		require.Equal(t, 2, f.readyCalls())
	})

	t.Run("Ready with a ready function that fails shows it on the full page", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		f.state = sidecar.State{Phase: sidecar.Ready}
		f.readyErr = errors.New("the remote origin of /work isn't an Atomic project URL")
		for _, headers := range []map[string]string{nil, htmx} {
			w := serve(t, newSetupSite(t, f), http.MethodGet, "/setup", headers)
			require.Equal(t, http.StatusOK, w.Code)
			require.Empty(t, w.Header().Get("Location"))
			body := w.Body.String()
			require.True(t, isFullPage(body))
			require.Contains(t, body, "The project is cloned, but the editor couldn&#39;t open it.")
			require.Contains(t, body, "the remote origin of /work isn&#39;t an Atomic project URL")
			require.Contains(t, body, `hx-trigger="every 2s"`) // the poll tries again
		}
	})
}

func TestSetupMessages(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		target string
		change func(*fakeSetup)
		status int
		want   []string
		absent []string
	}{
		{
			name:   "no workspaces",
			target: "/setup",
			change: func(f *fakeSetup) { f.workspaces = nil },
			status: http.StatusOK,
			want:   []string{"No workspaces in org acme on https://atomic.storage for identity ed.", "atomic workspace create &lt;name&gt; --org acme", `href="/setup">Reload</a>`},
		},
		{
			name:   "a workspace with no projects",
			target: "/setup?workspace=docs",
			change: func(f *fakeSetup) { f.projects = []sidecar.Project{} },
			status: http.StatusOK,
			want:   []string{"No projects in workspace docs.", "atomic project create &lt;name&gt; -w docs", `href="/setup">Back</a>`},
		},
		{
			name:   "a project with no views",
			target: "/setup?workspace=docs&project=handbook",
			change: func(f *fakeSetup) { f.views = nil },
			status: http.StatusOK,
			want:   []string{"Project handbook has no views on atomic.storage yet, so there is nothing to clone.", "Push a view to it with the atomic CLI first.", `href="/setup?workspace=docs">Back</a>`},
			absent: []string{"Clone</button>", `name="view"`},
		},
		{
			name:   "Auth from a listing",
			target: "/setup",
			change: func(f *fakeSetup) {
				f.workspacesErr = setupErr(sidecar.Auth, "atomic.storage at https://atomic.storage refused identity 'ed' for org 'acme'")
			},
			status: http.StatusBadGateway,
			want:   []string{"atomic.storage refused the sidecar&#39;s identity.", "refused identity &#39;ed&#39;", "atomic identity register https://atomic.storage", `href="/setup">Retry</a>`},
		},
		{
			name:   "Offline from a listing",
			target: "/setup?workspace=docs",
			change: func(f *fakeSetup) {
				f.projectsErr = setupErr(sidecar.Offline, "atomic.storage at https://atomic.storage could not be reached, for org 'acme' as identity 'ed'")
			},
			status: http.StatusBadGateway,
			want:   []string{"Couldn&#39;t reach atomic.storage.", "could not be reached", `href="/setup?workspace=docs">Retry</a>`},
		},
		{
			name:   "Config from a listing",
			target: "/setup?workspace=docs&project=handbook",
			change: func(f *fakeSetup) {
				f.viewsErr = setupErr(sidecar.Config, "config.toml could not be read: no such file")
			},
			status: http.StatusBadGateway,
			want:   []string{"config.toml could not be read: no such file", "Fix ~/.atomic/config.toml, then Retry.", `href="/setup?workspace=docs&amp;project=handbook">Retry</a>`},
		},
		{
			name:   "Unavailable",
			target: "/setup",
			change: func(f *fakeSetup) { f.stateErr = setupErr(sidecar.Unavailable, "") },
			status: http.StatusServiceUnavailable,
			want:   []string{"The sidecar isn&#39;t answering.", `href="/setup">Retry</a>`},
			absent: []string{`id="workspaces"`},
		},
		{
			name:   "Unavailable from a listing",
			target: "/setup",
			change: func(f *fakeSetup) { f.workspacesErr = setupErr(sidecar.Unavailable, "") },
			status: http.StatusServiceUnavailable,
			want:   []string{"The sidecar isn&#39;t answering.", `href="/setup">Retry</a>`},
		},
		{
			name:   "a clone failure",
			target: "/setup",
			change: func(f *fakeSetup) {
				f.state.LastFailure = &sidecar.Failure{Reason: sidecar.Clone, Message: "apply failed: change 7 is missing"}
			},
			status: http.StatusOK,
			want:   []string{"The last clone failed.", "apply failed: change 7 is missing", `id="workspaces"`},
		},
		{
			name:   "Timeout from last_failure",
			target: "/setup",
			change: func(f *fakeSetup) {
				f.state.LastFailure = &sidecar.Failure{Reason: sidecar.Timeout, Message: "timed out"}
			},
			status: http.StatusOK,
			want:   []string{"The clone took longer than ATOMICD_CLONE_TIMEOUT allows, and was removed.", `id="workspaces"`},
		},
		{
			name:   "Interrupted from last_failure",
			target: "/setup",
			change: func(f *fakeSetup) {
				f.state.LastFailure = &sidecar.Failure{Reason: sidecar.Interrupted, Message: "interrupted"}
			},
			status: http.StatusOK,
			want:   []string{"The last clone was interrupted, and its partial working copy was removed.", `id="workspaces"`},
		},
		{
			name:   "a workspace that isn't there",
			target: "/setup?workspace=gone",
			change: func(f *fakeSetup) {
				f.projectsErr = setupErr(sidecar.NotFound, "workspace gone was not found on https://atomic.storage")
			},
			status: http.StatusNotFound,
			want:   []string{"workspace gone was not found on https://atomic.storage", `href="/setup">Back</a>`},
		},
		{
			name:   "a call that timed out",
			target: "/setup",
			change: func(f *fakeSetup) { f.stateErr = setupErr(sidecar.Timeout, "") },
			status: http.StatusGatewayTimeout,
			want:   []string{"DOCEDIT_RPC_TIMEOUT", `href="/setup">Retry</a>`},
		},
	}
	for _, c := range cases {
		f := unconfigured()
		c.change(f)
		w := serve(t, newSetupSite(t, f), http.MethodGet, c.target, nil)
		require.Equal(t, c.status, w.Code, c.name)
		require.True(t, isFullPage(w.Body.String()), c.name)
		for _, want := range c.want {
			require.Contains(t, w.Body.String(), want, c.name)
		}
		for _, absent := range c.absent {
			require.NotContains(t, w.Body.String(), absent, c.name)
		}
	}
}

func TestSetupEscaping(t *testing.T) {
	t.Parallel()
	const evil = `<script>alert(1)</script>`
	const escaped = `&lt;script&gt;alert(1)&lt;/script&gt;`

	tel := humustest.NewTelemetry()
	sdk, err := tel.Builder()(t.Context(), bedrock.Process{}, nil)
	require.NoError(t, err)
	o := setupOptions(unconfigured())
	f := o.Client.(*fakeSetup)
	f.projects = append(f.projects, sidecar.Project{Slug: "x", Name: "Evil " + evil, DefaultView: "main"})
	f.state.LastFailure = &sidecar.Failure{Reason: sidecar.Clone, Message: "failed: " + evil}
	f.readyErr = errors.New("ready: " + evil)
	h, err := web.NewSetup(&humus.Setup{Telemetry: sdk}, o)
	require.NoError(t, err)

	w := serve(t, h, http.MethodGet, "/setup?workspace=docs", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), evil)
	require.Contains(t, w.Body.String(), "Evil "+escaped)
	require.Contains(t, w.Body.String(), "failed: "+escaped)

	f.mu.Lock()
	f.state = sidecar.State{Phase: sidecar.Ready}
	f.mu.Unlock()
	w = serve(t, h, http.MethodGet, "/setup/status", htmx)
	require.NotContains(t, w.Body.String(), evil)
	require.Contains(t, w.Body.String(), "ready: "+escaped)

	// A failure the pages don't explain is a 500 that the Site records, by
	// its Error alone, which never holds the sidecar's message.
	f.mu.Lock()
	f.stateErr = &sidecar.Error{Op: "setup state", Reason: sidecar.Internal, Message: "secret " + evil}
	f.mu.Unlock()
	w = serve(t, h, http.MethodGet, "/setup", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.NotContains(t, w.Body.String(), "secret")

	logs := tel.Logs()
	require.NotEmpty(t, logs)
	for _, rec := range logs {
		texts := []string{rec.Body().String()}
		rec.WalkAttributes(func(kv attribute.KeyValue) bool {
			texts = append(texts, kv.Value.Emit())
			return true
		})
		for _, text := range texts {
			require.NotContains(t, text, "secret")
			require.NotContains(t, text, "<script>")
		}
	}
	for _, span := range tel.Spans() {
		for _, ev := range span.Events() {
			for _, kv := range ev.Attributes {
				require.NotContains(t, kv.Value.Emit(), "secret")
				require.NotContains(t, kv.Value.Emit(), "<script>")
			}
		}
	}
}

func TestSetupDeadlines(t *testing.T) {
	t.Parallel()
	f := unconfigured()
	h := newSetupSite(t, f)
	serve(t, h, http.MethodGet, "/setup?workspace=docs&project=handbook", nil)
	serve(t, h, http.MethodGet, "/setup/views?workspace=docs&project=handbook", htmx)
	postClone(t, h, cloneFields("docs", "handbook", "main"), nil)
	calls := f.callLog()
	for _, want := range []string{"SetupState", "Workspaces", "Projects docs", "RemoteViews docs/handbook", "StartClone docs/handbook/main"} {
		require.Contains(t, calls, want)
	}
	require.Empty(t, f.undeadlined())
}

func TestSetupConcurrency(t *testing.T) {
	t.Parallel()
	f := unconfigured()
	h := newSetupSite(t, f)

	type result struct {
		who    string
		status int
	}
	results := make(chan result, 64)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/setup/status?workspace=docs&project=handbook&view=main", nil)
				r.Host = testHost
				r.AddCookie(sessionCookie())
				r.Header.Set("HX-Request", "true")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				results <- result{who: "poll " + string(rune('0'+i)), status: w.Code}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		body := url.Values{"workspace": {"docs"}, "project": {"handbook"}, "view": {"main"}}.Encode()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/setup/clone", strings.NewReader(body))
		r.Host = testHost
		r.AddCookie(sessionCookie())
		r.Header.Set("HX-Request", "true")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		results <- result{who: "clone", status: w.Code}
	}()
	wg.Wait()
	close(results)

	var n int
	for res := range results {
		n++
		require.Equal(t, http.StatusOK, res.status, res.who)
	}
	require.Equal(t, 21, n)
	require.Contains(t, f.callLog(), "StartClone docs/handbook/main")
}

// editorRoutes is one request to each of the editor's routes, as its page
// sends them.
func editorRoutes() []struct{ method, target string } {
	return []struct{ method, target string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/files/README.md"},
		{http.MethodPut, "/files/README.md"},
		{http.MethodGet, "/tree"},
		{http.MethodGet, "/changes"},
		{http.MethodPost, "/changes"},
		{http.MethodGet, "/views"},
		{http.MethodPost, "/views"},
		{http.MethodPut, "/views/current"},
		{http.MethodGet, "/views/new"},
		{http.MethodGet, "/push"},
		{http.MethodPost, "/push"},
	}
}

// TestSetupModeEditorRoutes is the editor's routes in setup mode (sidecar
// design §12.8): a GET is a 303 to /setup, any other method a 409 saying
// setup isn't finished, and none of them reaches the sidecar.
func TestSetupModeEditorRoutes(t *testing.T) {
	t.Parallel()

	t.Run("GET is a 303 to /setup, anything else a 409", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		for _, c := range editorRoutes() {
			name := c.method + " " + c.target
			w := serve(t, h, c.method, c.target, nil)
			requireSecurityHeaders(t, w.Header(), name)
			if c.method == http.MethodGet {
				require.Equal(t, http.StatusSeeOther, w.Code, name)
				require.Equal(t, "/setup", w.Header().Get("Location"), name)
				continue
			}
			require.Equal(t, http.StatusConflict, w.Code, name)
			require.Contains(t, w.Body.String(), "setup isn&#39;t finished", name)
			require.Empty(t, w.Header().Get("Location"), name)
		}
		require.Empty(t, f.callLog())
		require.Zero(t, f.readyCalls())
	})

	t.Run("they sit behind the guards", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		for _, c := range editorRoutes() {
			name := c.method + " " + c.target
			w := send(t, h, withoutCookie(newRequest(t, c.method, c.target, nil)))
			require.Equal(t, http.StatusForbidden, w.Code, name)
			require.Contains(t, w.Body.String(), noSession, name)

			r := newRequest(t, c.method, c.target, nil)
			r.Host = "evil.example:" + testPort
			require.Equal(t, http.StatusMisdirectedRequest, send(t, h, r).Code, name)
		}
		require.Empty(t, f.callLog())
	})

	t.Run("the printed link sets the session first", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		h := newSetupSite(t, f)
		w := send(t, h, withoutCookie(newRequest(t, http.MethodGet, "/?"+tokenQuery(), nil)))
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/", w.Header().Get("Location"))
		require.Len(t, w.Result().Cookies(), 1)

		// The cookie it set then reaches /setup through the editor's home.
		w = serve(t, h, http.MethodGet, "/", nil)
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Equal(t, "/setup", w.Header().Get("Location"))
		require.Empty(t, f.callLog())
	})

	t.Run("a change without htmx is still a 400", func(t *testing.T) {
		t.Parallel()
		f := unconfigured()
		r := newRequest(t, http.MethodPost, "/changes", nil)
		r.Header.Del("HX-Request")
		require.Equal(t, http.StatusBadRequest, send(t, newSetupSite(t, f), r).Code)
	})
}
