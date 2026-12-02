// Package web is the editor's browser UI: one page, its htmx fragments, and
// the static files they load (design §5).
//
// New builds the hypermedia Site from an Editor and the run's display labels.
// Every page and fragment is an html/template parsed inside New from files
// embedded in the binary, so the package holds no template, no clock and no
// handle on the host. Its only package-level values are the embedded files,
// the typed paths and query parameters of §5.1, which never change, and its
// sentinel errors.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"path"
	"slices"

	"github.com/z5labs/humus"
	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// files holds the templates and the static directory. StaticFiles serves
// static/, and every template set is parsed from templates/.
//
//go:embed static templates
var files embed.FS

// The typed paths and query parameters of design §5.1. Each one routes its
// requests and builds every link to them.
var (
	FilePath    = hypermedia.PathParam[string]("path").MinLength(1).MaxLength(4096)
	Home        = hypermedia.Root()
	File        = hypermedia.Root().Lit("files").Rest(FilePath)
	TreePath    = hypermedia.Root().Lit("tree")
	Changes     = hypermedia.Root().Lit("changes")
	Views       = hypermedia.Root().Lit("views")
	CurrentView = Views.Lit("current")
	Push        = hypermedia.Root().Lit("push")
	Asset       = hypermedia.PathParam[string]("file")
	Static      = hypermedia.Root().Lit("static").Rest(Asset)
	AllViews    = hypermedia.QueryParam[bool]("all")
	Switched    = hypermedia.QueryParam[string]("switched") // set by the switch redirect
	Closed      = hypermedia.QueryParam[string]("closed")   // set by the switch redirect; ParsePath before display
)

// The problems New reports, each wrapped with what was wrong.
var (
	// ErrNoSetup is a nil *humus.Setup.
	ErrNoSetup = errors.New("web: the humus Setup is nil")

	// ErrInvalidOptions is an Options field that is missing or out of range.
	ErrInvalidOptions = errors.New("web: invalid Options")
)

// htmxConfig is the content of the page's htmx-config meta (design §5.2).
// It turns off eval and the history cache (D17), and swaps the 409 and 422
// refusals and the 4xx/5xx error pages that the handlers render.
const htmxConfig = `{"allowEval":false,"includeIndicatorStyles":false,"historyCacheSize":0,"responseHandling":[{"code":"204","swap":false},{"code":"[23]..","swap":true},{"code":"409","swap":true},{"code":"422","swap":true},{"code":"[45]..","swap":true,"error":true}]}`

// Editor is what the handlers call on *editor.Service. Each later story adds
// only the methods its routes use.
type Editor interface {
	Tree(ctx context.Context) (editor.TreeView, error)
	Open(ctx context.Context, p workspace.Path) (editor.OpenFile, error)
	Save(ctx context.Context, req editor.SaveRequest) (editor.OpenFile, error)
	Changes(ctx context.Context) (editor.ChangesView, error)
	Record(ctx context.Context, req editor.RecordRequest) (editor.Recorded, error)
	Overview(ctx context.Context, allViews bool) (editor.Overview, error)
	SwitchView(ctx context.Context, req editor.SwitchRequest) (editor.Switched, error)
	CreateView(ctx context.Context, req editor.CreateViewRequest) (editor.CreatedView, error)
	PushPlan(ctx context.Context) (editor.PushPlan, error)
	Push(ctx context.Context, req editor.PushRequest) (editor.Pushed, error)
}

// Options are New's dependencies and the run's display labels. Every field is
// required except Warnings.
type Options struct {
	Editor       Editor
	Port         string // the configured listen port: the Host allowlist and the cookie name
	Token        []byte // the per-run session secret, 32 bytes (§8.1)
	MaxFileBytes int64
	Project      string // display label: the normalised project URL
	WorkDir      string
	Warnings     []string // startup warnings (atomic version, bootstrap, ...)
}

// New returns the editor's Site, wrapped in design §8.1's middleware: the
// Host allowlist, the session, cross-origin protection, the body limit, the
// security headers and the htmx check. It returns one error naming every
// problem with s and o, and never substitutes a default for a missing one.
func New(s *humus.Setup, o Options) (http.Handler, error) {
	var errs []error
	if s == nil {
		errs = append(errs, ErrNoSetup)
	}
	if o.Editor == nil {
		errs = append(errs, invalid("Editor is nil"))
	}
	if !validPort(o.Port) {
		errs = append(errs, invalid("Port is not a decimal number from 1 to 65535"))
	}
	if len(o.Token) != tokenLen {
		errs = append(errs, invalid(fmt.Sprintf("Token is %d bytes, not %d", len(o.Token), tokenLen)))
	}
	if o.MaxFileBytes <= 0 {
		errs = append(errs, invalid("MaxFileBytes is not positive"))
	}
	if o.Project == "" {
		errs = append(errs, invalid("Project is empty"))
	}
	if o.WorkDir == "" {
		errs = append(errs, invalid("WorkDir is empty"))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	tmpl, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	ui := &ui{
		editor:       o.Editor,
		maxFileBytes: o.MaxFileBytes,
		project:      o.Project,
		workDir:      o.WorkDir,
		warnings:     slices.Clone(o.Warnings),
		tmpl:         tmpl,
	}
	site, err := hypermedia.NewSite(s, ErrorPage, []hypermedia.Route{
		hypermedia.NewRoute(http.MethodGet, Home, ui.home),
		hypermedia.NewRoute(http.MethodGet, File, ui.file),
		hypermedia.NewRoute(http.MethodPut, File, ui.save),
		hypermedia.NewRoute(http.MethodGet, TreePath, ui.tree),
		hypermedia.NewRoute(http.MethodGet, Changes, ui.changes),
		hypermedia.NewRoute(http.MethodPost, Changes, ui.record),
		hypermedia.NewRoute(http.MethodGet, Views, ui.views),
		hypermedia.NewRoute(http.MethodPost, Views, ui.createView),
		hypermedia.NewRoute(http.MethodPut, CurrentView, ui.switchView),
		hypermedia.NewRoute(http.MethodGet, NewView, ui.newView),
		hypermedia.NewRoute(http.MethodGet, Push, ui.pushConfirmView),
		hypermedia.NewRoute(http.MethodPost, Push, ui.push),
		hypermedia.NewRoute(http.MethodGet, Static, serveStatic(StaticFiles())),
		// Setup is finished once the editor runs (sidecar design §12.8).
		hypermedia.NewRoute(http.MethodGet, SetupHome, toEditor),
		hypermedia.NewRoute(http.MethodGet, SetupProjects, toEditor),
		hypermedia.NewRoute(http.MethodGet, SetupViews, toEditor),
		hypermedia.NewRoute(http.MethodPost, SetupClone, toEditor),
		hypermedia.NewRoute(http.MethodGet, SetupStatus, toEditor),
	})
	if err != nil {
		return nil, err
	}
	return guard(o, site), nil
}

// toEditor answers a setup route once setup is finished: HX-Redirect to the
// editor for htmx, so a poll from a setup page still open replaces the whole
// page, and a 303 to it otherwise.
func toEditor(w http.ResponseWriter, r *http.Request) error {
	if isFragment(r) {
		return redirect(w, Home.URL().String())
	}
	return seeOther(w, Home.URL().String())
}

// invalid is an ErrInvalidOptions naming what is wrong.
func invalid(what string) error {
	return fmt.Errorf("%w: Options.%s", ErrInvalidOptions, what)
}

// parseTemplates parses every template in templates/. New and ErrorPage each
// call it, so no template set outlives the value that uses it.
func parseTemplates() (*template.Template, error) {
	return template.New("web").Funcs(template.FuncMap{
		"static": func(name string) string {
			return Static.URL(hypermedia.Arg(Asset, name)).String()
		},
	}).ParseFS(files, "templates/*.html")
}

// ui serves the routes. Its fields are set once, by New.
type ui struct {
	editor       Editor
	maxFileBytes int64 // PUT /files refuses larger text
	project      string
	workDir      string
	warnings     []string
	tmpl         *template.Template
}

// pageView is the data of the full page.
type pageView struct {
	HTMXConfig string
	HomeURL    string
	Project    string
	WorkDir    string
	Warnings   []string
	Viewbar    viewbarView
	Banner     viewsBanner
	Notices    notices
	Tree       treeView
	Editor     *editorView // the open file, or nil
	Changes    changesView
	Dialog     *newViewForm // the new-view form in #dialog, or nil
	PushDialog *pushConfirm // the push confirmation in #dialog, or nil
}

// home serves GET /: always the full page, with no file open, and the
// notices a switch redirect asked for.
func (u *ui) home(w http.ResponseWriter, r *http.Request) error {
	page, err := u.fullPage(r, nil, false)
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "page", page)
}

// fullPage is the full page with open as the open file, or with no file
// open when open is nil, and the viewbar showing every view when all is
// set. The changes panel ticks the open file's box when it is recordable
// (#23's planner note): only this full page knows F. The page says what a
// switch redirect's switched and closed ask it to, when its Overview
// vouches for them.
func (u *ui) fullPage(r *http.Request, open *editorView, all bool) (pageView, error) {
	tv, err := u.editor.Tree(r.Context())
	if err != nil {
		return pageView{}, err
	}
	cv, err := u.editor.Changes(r.Context())
	if err != nil {
		return pageView{}, err
	}
	o, err := u.editor.Overview(r.Context(), all)
	if err != nil {
		return pageView{}, err
	}
	var checked []string
	if open != nil {
		checked = []string{open.Path}
	}
	return pageView{
		HTMXConfig: htmxConfig,
		HomeURL:    Home.URL().String(),
		Project:    u.project,
		WorkDir:    u.workDir,
		Warnings:   u.warnings,
		Viewbar:    newViewbarView(o),
		Banner:     newViewsBanner(o, u.workDir),
		Notices:    readNotices(r, o),
		Tree:       newTreeView(tv),
		Editor:     open,
		Changes:    newChangesView(cv, checked, ""),
	}, nil
}

// tree serves GET /tree: the tree fragment for htmx, the full page otherwise.
func (u *ui) tree(w http.ResponseWriter, r *http.Request) error {
	if !isFragment(r) {
		return u.home(w, r)
	}
	tv, err := u.editor.Tree(r.Context())
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "tree", newTreeView(tv))
}

// fail answers a Busy or Locked editor.Refusal with a 503 that carries its
// Message: retargeted into #flash for htmx, a full error page otherwise. Any
// other error is returned, for the ErrorPage.
func (u *ui) fail(w http.ResponseWriter, r *http.Request, err error) error {
	var ref *editor.Refusal
	if !errors.As(err, &ref) || (ref.Reason != editor.Busy && ref.Reason != editor.Locked) {
		return err
	}
	view := errorView{
		Title:   http.StatusText(http.StatusServiceUnavailable),
		Message: ref.Message,
		HomeURL: Home.URL().String(),
	}
	return renderError(w, r, u.tmpl, http.StatusServiceUnavailable, view)
}

// isFragment reports whether r gets a fragment rather than the full page:
// an htmx request that isn't restoring history (design §5.1).
func isFragment(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-History-Restore-Request") != "true"
}

// render executes the template name with data into a buffer and, only once
// that succeeds, writes it with status and Cache-Control: no-store. A
// template error is returned before anything is written, so the ErrorPage
// answers it.
func render(w http.ResponseWriter, tmpl *template.Template, status int, name string, data any) error {
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		return err
	}
	h := w.Header()
	h.Add("Vary", "HX-Request")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, err := b.WriteTo(w)
	return err
}

// treeView is the data of the tree fragment.
type treeView struct {
	URL       string
	Nodes     []*treeNode
	Truncated bool
}

// treeNode is one entry of the tree, with the entries below it when it is a
// directory.
type treeNode struct {
	Name       string // the base name, or the whole path when its directory isn't listed
	Path       string
	Dir        bool
	URL        string // a file's link; "" for a directory
	Badge      string
	BadgeTitle string
	Children   []*treeNode
}

// newTreeView nests tv's entries under their directories. Files.List walks
// in lexical order, so a directory comes before its contents; an entry whose
// directory isn't listed goes at the top level under its whole path.
func newTreeView(tv editor.TreeView) treeView {
	var top []*treeNode
	dirs := make(map[string]*treeNode)
	for _, e := range tv.Entries {
		p := e.Path.String()
		n := &treeNode{Name: path.Base(p), Path: p, Dir: e.Dir, Badge: e.Badge, BadgeTitle: badgeTitle(e.Badge)}
		if e.Dir {
			dirs[p] = n
		} else {
			n.URL = File.URL(hypermedia.Arg(FilePath, p)).String()
		}
		dir := path.Dir(p)
		if dir == "." {
			top = append(top, n)
			continue
		}
		parent, ok := dirs[dir]
		if !ok {
			n.Name = p
			top = append(top, n)
			continue
		}
		parent.Children = append(parent.Children, n)
	}
	return treeView{URL: TreePath.URL().String(), Nodes: top, Truncated: tv.Truncated}
}

// badgeTitle spells out a status badge (design §4.3).
func badgeTitle(badge string) string {
	switch badge {
	case "M":
		return "modified, not recorded"
	case "A":
		return "added, not recorded"
	case "?":
		return "untracked"
	case "C":
		return "conflicted"
	case "T":
		return "type changed, not recorded"
	case "P":
		return "permissions changed, not recorded"
	}
	return ""
}
