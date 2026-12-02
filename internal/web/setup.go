package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/z5labs/humus"
	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
)

// The typed paths of the setup pages (sidecar design §12.8), and the query
// parameters and form fields that name a choice. The query parameters are
// checked by readChoice and the form fields by readCloneForm, against
// §12.10's input rules, before any call to the sidecar.
var (
	SetupHome     = hypermedia.Root().Lit("setup")
	SetupProjects = SetupHome.Lit("projects")
	SetupViews    = SetupHome.Lit("views")
	SetupClone    = SetupHome.Lit("clone")
	SetupStatus   = SetupHome.Lit("status")

	WorkspaceParam = hypermedia.QueryParam[string]("workspace")
	ProjectParam   = hypermedia.QueryParam[string]("project")
	ViewParam      = hypermedia.QueryParam[string]("view")

	WorkspaceField = hypermedia.Field[string]("workspace").Required().MaxLength(maxSlugBytes)
	ProjectField   = hypermedia.Field[string]("project").Required().MaxLength(maxSlugBytes)
	ViewField      = hypermedia.Field[string]("view").Required()
)

// The input rules of sidecar design §12.10.
const (
	maxSlugBytes = 100
	maxViewBytes = 255
)

// The problems of a choice that breaks §12.10's rules. None of them repeats
// the value.
const (
	slugProblem      = "must be 1 to 100 of A-Z, a-z, 0-9, '.', '_' and '-', and not '.' or '..'"
	viewRuleProblem  = "must be 1 to 255 bytes of UTF-8 with no control characters"
	repeatedProblem  = "was sent more than once"
	missingProblem   = "is required"
	noWorkspaceFirst = "project needs a workspace"
	noProjectFirst   = "view needs a project"
)

// What the setup pages say (sidecar design §12.8, What the page says).
const (
	unavailableText  = "The sidecar isn't answering."
	unavailableNote  = "Check that atomicd is running and that DOCEDIT_ATOMICD_SOCKET names its socket, then Retry."
	callTimeoutText  = "The sidecar didn't answer within DOCEDIT_RPC_TIMEOUT."
	authText         = "atomic.storage refused the sidecar's identity."
	authNote         = "Register the identity with atomic.storage, then Retry:"
	authCommand      = "atomic identity register https://atomic.storage"
	setupOfflineText = "Couldn't reach atomic.storage."
	offlineNoteText  = "Check the network and the server profile, then Retry."
	configNote       = "Fix ~/.atomic/config.toml, then Retry."
	notFoundNote     = "It may have been removed or renamed; go Back and pick again."
	remoteNote       = "Retry, or go Back and pick again."
	noViewsNote      = "Push a view to it with the atomic CLI first."
	cloneFailedText  = "The last clone failed."
	cloneTimeout     = "The clone took longer than ATOMICD_CLONE_TIMEOUT allows, and was removed."
	interruptedText  = "The last clone was interrupted, and its partial working copy was removed."
	inProgressText   = "A clone is already running."
	readyFailedText  = "The project is cloned, but the editor couldn't open it."
)

// SetupClient is what the setup pages call on *atomicrpc.Client: exactly the
// five setup calls of sidecar design §12.8.
type SetupClient interface {
	SetupState(ctx context.Context) (setup.State, error)
	Workspaces(ctx context.Context) (setup.Server, []setup.Workspace, error)
	Projects(ctx context.Context, ws string) ([]setup.Project, error)
	RemoteViews(ctx context.Context, ws, p string) (repo.ProjectURL, []setup.RemoteView, error)
	StartClone(ctx context.Context, ws, p, view string) (setup.State, error)
}

// SetupOptions are NewSetup's dependencies. Every field is required.
type SetupOptions struct {
	Client SetupClient

	// Ready is called by GET /setup and GET /setup/status once the sidecar
	// is Ready. A nil error sends the browser to the editor; any other is
	// shown to the user, escaped, and the next poll calls Ready again. It
	// runs under the request's context, and may be called concurrently: it
	// must make calls after the first success cheap.
	Ready func(ctx context.Context) error

	// RPCTimeout is the deadline of each call to Client.
	RPCTimeout time.Duration

	// Port, Token and MaxFileBytes are Options' fields of the same names,
	// and set the same guards: the Host allowlist and the cookie name, the
	// session secret, and the body limit.
	Port         string
	Token        []byte
	MaxFileBytes int64
}

// NewSetup returns the setup pages of sidecar design §12.8, wrapped in the
// same middleware as New's Site. It returns one error naming every problem
// with s and o, and never substitutes a default for a missing one.
func NewSetup(s *humus.Setup, o SetupOptions) (http.Handler, error) {
	var errs []error
	if s == nil {
		errs = append(errs, ErrNoSetup)
	}
	if o.Client == nil {
		errs = append(errs, invalidSetup("Client is nil"))
	}
	if o.Ready == nil {
		errs = append(errs, invalidSetup("Ready is nil"))
	}
	if o.RPCTimeout <= 0 {
		errs = append(errs, invalidSetup("RPCTimeout is not positive"))
	}
	if !validPort(o.Port) {
		errs = append(errs, invalidSetup("Port is not a decimal number from 1 to 65535"))
	}
	if len(o.Token) != tokenLen {
		errs = append(errs, invalidSetup(fmt.Sprintf("Token is %d bytes, not %d", len(o.Token), tokenLen)))
	}
	if o.MaxFileBytes <= 0 {
		errs = append(errs, invalidSetup("MaxFileBytes is not positive"))
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	tmpl, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	su := &setupUI{
		client:  o.Client,
		ready:   o.Ready,
		timeout: o.RPCTimeout,
		tmpl:    tmpl,
	}
	site, err := hypermedia.NewSite(s, ErrorPage, []hypermedia.Route{
		hypermedia.NewRoute(http.MethodGet, SetupHome, su.home),
		hypermedia.NewRoute(http.MethodGet, SetupProjects, su.projects),
		hypermedia.NewRoute(http.MethodGet, SetupViews, su.views),
		hypermedia.NewRoute(http.MethodPost, SetupClone, su.clone),
		hypermedia.NewRoute(http.MethodGet, SetupStatus, su.status),
		hypermedia.NewRoute(http.MethodGet, Static, serveStatic(StaticFiles())),
	})
	if err != nil {
		return nil, err
	}
	return guard(Options{Port: o.Port, Token: o.Token, MaxFileBytes: o.MaxFileBytes}, setupOnly{site: site}), nil
}

// setupOnly serves the setup pages and the static files from site, and
// answers every other path, which is the editor's or nothing, as setup mode
// does (sidecar design §12.8): a GET or HEAD with a 303 to /setup, and any
// other method with a 409 saying setup isn't finished. It sits inside the
// guard, so the session exchange of the printed link, GET /?token=, still
// sets the cookie before anything redirects.
type setupOnly struct {
	site http.Handler
}

func (s setupOnly) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/setup" || strings.HasPrefix(p, "/setup/") || strings.HasPrefix(p, "/static/") {
		s.site.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// seeOther never fails.
		_ = seeOther(w, SetupHome.URL().String())
		return
	}
	errorPage(w, r, &hypermedia.RequestError{Status: http.StatusConflict, Err: errSetupNotFinished})
}

// invalidSetup is an ErrInvalidOptions naming what is wrong with
// SetupOptions.
func invalidSetup(what string) error {
	return fmt.Errorf("%w: SetupOptions.%s", ErrInvalidOptions, what)
}

// setupUI serves the setup routes. Its fields are set once, by NewSetup.
type setupUI struct {
	client  SetupClient
	ready   func(context.Context) error
	timeout time.Duration
	tmpl    *template.Template
}

// choice is the workspace, project and view a request names. Each is "" when
// it doesn't name one.
type choice struct {
	Workspace, Project, View string
}

// validSlug reports whether s follows §12.10's slug rule: 1 to 100 bytes of
// ASCII letters, digits, '-', '_' and '.', and neither "." nor "..".
func validSlug(s string) bool {
	if len(s) < 1 || len(s) > maxSlugBytes || s == "." || s == ".." {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// validView reports whether s follows §12.10's view-name rule: 1 to 255
// bytes of UTF-8 with no control characters.
func validView(s string) bool {
	if len(s) < 1 || len(s) > maxViewBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// fieldRule is the 422 of a query parameter or form field that breaks a rule.
// It names the field and the rule, never the value.
func fieldRule(name, problem string) error {
	return &hypermedia.RequestError{
		Status: http.StatusUnprocessableEntity,
		Param:  name,
		Err:    errors.New(name + " " + problem),
	}
}

// queryValue is q's value in r's query, or the 422 of a value sent more than
// once or one that doesn't unescape.
func queryValue(r *http.Request, q hypermedia.QueryParameter[string], name string) (string, error) {
	v, err := hypermedia.QueryFrom(r, q)
	if err != nil {
		return "", fieldRule(name, repeatedProblem)
	}
	return v, nil
}

// readChoice reads r's workspace, project and view query parameters. need
// is how many of them, in that order, are required; the rest are optional,
// but none may be sent without the ones before it. A value that breaks
// §12.10's rules is a 422.
func readChoice(r *http.Request, need int) (choice, error) {
	var c choice
	var err error
	if c.Workspace, err = queryValue(r, WorkspaceParam, "workspace"); err != nil {
		return choice{}, err
	}
	if c.Project, err = queryValue(r, ProjectParam, "project"); err != nil {
		return choice{}, err
	}
	if c.View, err = queryValue(r, ViewParam, "view"); err != nil {
		return choice{}, err
	}
	switch {
	case need >= 1 && c.Workspace == "":
		return choice{}, fieldRule("workspace", missingProblem)
	case need >= 2 && c.Project == "":
		return choice{}, fieldRule("project", missingProblem)
	case c.Workspace != "" && !validSlug(c.Workspace):
		return choice{}, fieldRule("workspace", slugProblem)
	case c.Project != "" && c.Workspace == "":
		return choice{}, fieldRule("project", noWorkspaceFirst)
	case c.Project != "" && !validSlug(c.Project):
		return choice{}, fieldRule("project", slugProblem)
	case c.View != "" && c.Project == "":
		return choice{}, fieldRule("view", noProjectFirst)
	case c.View != "" && !validView(c.View):
		return choice{}, fieldRule("view", viewRuleProblem)
	}
	return c, nil
}

// readCloneForm reads POST /setup/clone's three fields. A field that is
// missing, repeated or breaks §12.10's rules is a 422.
func readCloneForm(r *http.Request) (choice, error) {
	form, err := hypermedia.ReadForm(r, WorkspaceField, ProjectField, ViewField)
	if err != nil {
		return choice{}, err
	}
	for _, f := range []struct {
		field   hypermedia.FormField[string]
		name    string
		valid   func(string) bool
		problem string
	}{
		{WorkspaceField, "workspace", validSlug, slugProblem},
		{ProjectField, "project", validSlug, slugProblem},
		{ViewField, "view", validView, viewRuleProblem},
	} {
		if prob := form.Problem(f.field); prob != nil {
			switch prob.Rule {
			case hypermedia.Repeated:
				return choice{}, fieldRule(f.name, repeatedProblem)
			case hypermedia.Missing:
				return choice{}, fieldRule(f.name, missingProblem)
			}
			return choice{}, fieldRule(f.name, f.problem)
		}
		if !f.valid(hypermedia.FieldFrom(form, f.field)) {
			return choice{}, fieldRule(f.name, f.problem)
		}
	}
	return choice{
		Workspace: hypermedia.FieldFrom(form, WorkspaceField),
		Project:   hypermedia.FieldFrom(form, ProjectField),
		View:      hypermedia.FieldFrom(form, ViewField),
	}, nil
}

// pageURL is the full setup page for c: GET /setup with the parts of c that
// are set.
func pageURL(c choice) string {
	u := SetupHome.URL()
	if c.Workspace != "" {
		u = u.With(WorkspaceParam, c.Workspace)
	}
	if c.Project != "" {
		u = u.With(ProjectParam, c.Project)
	}
	if c.View != "" {
		u = u.With(ViewParam, c.View)
	}
	return u.String()
}

// statusURL is the poll of a clone of c: GET /setup/status with the parts of
// c that are set, so the picker can select c again if the clone fails.
func statusURL(c choice) string {
	u := SetupStatus.URL()
	if c.Workspace != "" {
		u = u.With(WorkspaceParam, c.Workspace)
	}
	if c.Project != "" {
		u = u.With(ProjectParam, c.Project)
	}
	if c.View != "" {
		u = u.With(ViewParam, c.View)
	}
	return u.String()
}

// link is a labelled link.
type link struct {
	Label, URL string
}

// setupProblem is a failure or an empty list as the setup pages show it.
type setupProblem struct {
	Message string // what happened
	Detail  string // the sidecar's own words, or ""
	Note    string // what to do next, or ""
	Command string // a command of the atomic CLI to run, or ""
	Action  *link  // Retry, Reload or Back, or nil
	Alert   bool   // a failure, rather than an empty list
}

// setupPage is the data of the full setup page.
type setupPage struct {
	HTMXConfig string
	HomeURL    string
	Panel      setupPanel
}

// setupPanel is the content of #setup: exactly one of its fields is set.
type setupPanel struct {
	Problem  *setupProblem // the setup state couldn't be read
	Progress *progressView // Cloning, or Ready with a failed switch
	Picker   *pickerView   // Unconfigured
}

// progressView is the data of the progress panel, which polls its StatusURL
// every two seconds.
type progressView struct {
	StatusURL    string
	Workspace    string
	Project      string
	View         string
	Step         string
	Done, Total  uint64
	HasProgress  bool
	Note         string        // inProgressText for a clone started elsewhere, or ""
	ReadyProblem *setupProblem // the ready function's error, or nil
}

// pickerView is the data of the picker: the last clone's failure, then the
// workspaces, then the chosen workspace's projects and, inside them, the
// chosen project's views.
type pickerView struct {
	Failure    *setupProblem
	Workspaces workspacesView
	Projects   *projectsView // nil when no workspace is chosen
}

// choiceLink is one workspace or project of the picker: a link to the full
// page with it chosen, which htmx turns into a fetch of the next list.
type choiceLink struct {
	Name, Slug string
	PageURL    string // the full page, for a browser without JavaScript
	FetchURL   string // the next list's fragment
	Current    bool
}

// workspacesView is the data of the picker's workspace list.
type workspacesView struct {
	Problem *setupProblem
	Items   []choiceLink
}

// projectsView is the data of the projects fragment.
type projectsView struct {
	Workspace string
	Problem   *setupProblem
	Items     []choiceLink
	Views     *viewsView // nil when no project is chosen
}

// viewsView is the data of the views fragment.
type viewsView struct {
	Workspace, Project string
	CloneURL           string
	Problem            *setupProblem
	Options            []viewRadio // empty when there is nothing to clone
}

// viewRadio is one view of the views fragment.
type viewRadio struct {
	Name, Scope, Parent string
	Changes             string
	Default             bool // the project's default view
	Checked             bool // the choice of the clone that failed
}

// call runs f under the RPCTimeout deadline.
func (su *setupUI) call(ctx context.Context, f func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, su.timeout)
	defer cancel()
	return f(ctx)
}

// state calls SetupState.
func (su *setupUI) state(ctx context.Context) (setup.State, error) {
	var s setup.State
	err := su.call(ctx, func(ctx context.Context) error {
		var err error
		s, err = su.client.SetupState(ctx)
		return err
	})
	return s, err
}

// listProblem is a failed setup call as the setup pages show it, with the
// status its answer carries, and back as the page to go Back to. A failure
// the pages don't explain is returned, for the ErrorPage; its text names no
// message of the sidecar's (setup.Error.Error), so the Site can record it.
func listProblem(err error, retry, back string) (int, *setupProblem, error) {
	var se *setup.Error
	if !errors.As(err, &se) {
		return 0, nil, err
	}
	retryLink := &link{Label: "Retry", URL: retry}
	p := &setupProblem{Alert: true, Action: retryLink}
	status := http.StatusBadGateway
	switch se.Reason {
	case setup.Unavailable:
		status = http.StatusServiceUnavailable
		p.Message, p.Note = unavailableText, unavailableNote
	case setup.Timeout:
		status = http.StatusGatewayTimeout
		p.Message = callTimeoutText
	case setup.Auth:
		p.Message, p.Detail, p.Note, p.Command = authText, se.Message, authNote, authCommand
	case setup.Offline:
		p.Message, p.Detail, p.Note = setupOfflineText, se.Message, offlineNoteText
	case setup.Config:
		p.Message, p.Note = se.Message, configNote
	case setup.NotFound:
		status = http.StatusNotFound
		p.Message, p.Note = se.Message, notFoundNote
		p.Action = &link{Label: "Back", URL: back}
	case setup.Remote:
		p.Message, p.Note = se.Message, remoteNote
	case setup.InvalidArgument:
		status = http.StatusUnprocessableEntity
		p.Message = se.Message
		p.Action = &link{Label: "Back", URL: back}
	default:
		return 0, nil, err
	}
	return status, p, nil
}

// failureProblem is the last clone's failure as the picker shows it.
func failureProblem(f setup.Failure, retry string) *setupProblem {
	p := &setupProblem{Alert: true, Message: cloneFailedText, Detail: f.Message}
	switch f.Reason {
	case setup.Timeout:
		p.Message = cloneTimeout
	case setup.Interrupted:
		p.Message = interruptedText
	case setup.Auth:
		p.Message, p.Note, p.Command = authText, authNote, authCommand
	case setup.Offline:
		p.Message, p.Note = setupOfflineText, offlineNoteText
	case setup.Config:
		p.Message, p.Detail, p.Note = f.Message, "", configNote
		p.Action = &link{Label: "Retry", URL: retry}
	}
	return p
}

// picker reads the lists of the picker for c, after a failure when f isn't
// nil. Its status is that of the first listing that failed, or 200. A
// listing it can't explain is returned, for the ErrorPage.
func (su *setupUI) picker(ctx context.Context, c choice, f *setup.Failure) (int, *pickerView, error) {
	pv := &pickerView{}
	if f != nil {
		pv.Failure = failureProblem(*f, pageURL(c))
	}
	var server setup.Server
	var list []setup.Workspace
	err := su.call(ctx, func(ctx context.Context) error {
		var err error
		server, list, err = su.client.Workspaces(ctx)
		return err
	})
	if err != nil {
		status, p, err := listProblem(err, pageURL(c), SetupHome.URL().String())
		if err != nil {
			return 0, nil, err
		}
		pv.Workspaces.Problem = p
		return status, pv, nil
	}
	if len(list) == 0 {
		pv.Workspaces.Problem = &setupProblem{
			Message: "No workspaces in org " + server.Org + " on " + server.URL + " for identity " + server.Identity + ".",
			Note:    "Create one with the atomic CLI, then Reload:",
			Command: "atomic workspace create <name> --org " + server.Org,
			Action:  &link{Label: "Reload", URL: SetupHome.URL().String()},
		}
		return http.StatusOK, pv, nil
	}
	for _, w := range list {
		pv.Workspaces.Items = append(pv.Workspaces.Items, choiceLink{
			Name:     w.Name,
			Slug:     w.Slug,
			PageURL:  pageURL(choice{Workspace: w.Slug}),
			FetchURL: SetupProjects.URL().With(WorkspaceParam, w.Slug).String(),
			Current:  w.Slug == c.Workspace,
		})
	}
	if c.Workspace == "" {
		return http.StatusOK, pv, nil
	}
	status, projects, err := su.projectList(ctx, c)
	if err != nil {
		return 0, nil, err
	}
	pv.Projects = projects
	return status, pv, nil
}

// projectList reads the projects of c's workspace and, when c names a
// project, its views.
func (su *setupUI) projectList(ctx context.Context, c choice) (int, *projectsView, error) {
	pv := &projectsView{Workspace: c.Workspace}
	var list []setup.Project
	err := su.call(ctx, func(ctx context.Context) error {
		var err error
		list, err = su.client.Projects(ctx, c.Workspace)
		return err
	})
	if err != nil {
		status, p, err := listProblem(err, pageURL(choice{Workspace: c.Workspace}), SetupHome.URL().String())
		if err != nil {
			return 0, nil, err
		}
		pv.Problem = p
		return status, pv, nil
	}
	if len(list) == 0 {
		pv.Problem = &setupProblem{
			Message: "No projects in workspace " + c.Workspace + ".",
			Note:    "Create one with the atomic CLI, then Reload, or go Back:",
			Command: "atomic project create <name> -w " + c.Workspace,
			Action:  &link{Label: "Back", URL: SetupHome.URL().String()},
		}
		return http.StatusOK, pv, nil
	}
	defaultView := ""
	for _, p := range list {
		pv.Items = append(pv.Items, choiceLink{
			Name:     p.Name,
			Slug:     p.Slug,
			PageURL:  pageURL(choice{Workspace: c.Workspace, Project: p.Slug}),
			FetchURL: SetupViews.URL().With(WorkspaceParam, c.Workspace).With(ProjectParam, p.Slug).String(),
			Current:  p.Slug == c.Project,
		})
		if p.Slug == c.Project {
			defaultView = p.DefaultView
		}
	}
	if c.Project == "" {
		return http.StatusOK, pv, nil
	}
	status, views, err := su.viewList(ctx, c, defaultView, true)
	if err != nil {
		return 0, nil, err
	}
	pv.Views = views
	return status, pv, nil
}

// viewList reads the remote views of c's project as radio buttons, with
// defaultView labelled as the project's default and c's view checked. When
// known is false the project's default view is read from Projects first.
func (su *setupUI) viewList(ctx context.Context, c choice, defaultView string, known bool) (int, *viewsView, error) {
	vv := &viewsView{Workspace: c.Workspace, Project: c.Project, CloneURL: SetupClone.URL().String()}
	back := pageURL(choice{Workspace: c.Workspace})
	if !known {
		var list []setup.Project
		err := su.call(ctx, func(ctx context.Context) error {
			var err error
			list, err = su.client.Projects(ctx, c.Workspace)
			return err
		})
		if err != nil {
			status, p, err := listProblem(err, pageURL(choice{Workspace: c.Workspace, Project: c.Project}), back)
			if err != nil {
				return 0, nil, err
			}
			vv.Problem = p
			return status, vv, nil
		}
		for _, p := range list {
			if p.Slug == c.Project {
				defaultView = p.DefaultView
			}
		}
	}
	var views []setup.RemoteView
	err := su.call(ctx, func(ctx context.Context) error {
		var err error
		_, views, err = su.client.RemoteViews(ctx, c.Workspace, c.Project)
		return err
	})
	if err != nil {
		status, p, err := listProblem(err, pageURL(choice{Workspace: c.Workspace, Project: c.Project}), back)
		if err != nil {
			return 0, nil, err
		}
		vv.Problem = p
		return status, vv, nil
	}
	if len(views) == 0 {
		vv.Problem = &setupProblem{
			Message: "Project " + c.Project + " has no views on atomic.storage yet, so there is nothing to clone.",
			Note:    noViewsNote,
			Action:  &link{Label: "Back", URL: back},
		}
		return http.StatusOK, vv, nil
	}
	for _, v := range views {
		vv.Options = append(vv.Options, viewRadio{
			Name:    v.Name,
			Scope:   v.Scope,
			Parent:  v.Parent,
			Changes: changeCount64(v.ChangeCount),
			Default: v.Name == defaultView,
			Checked: c.View != "" && v.Name == c.View,
		})
	}
	return http.StatusOK, vv, nil
}

// changeCount64 is "1 change" or "<n> changes".
func changeCount64(n uint64) string {
	if n == 1 {
		return "1 change"
	}
	return strconv.FormatUint(n, 10) + " changes"
}

// newProgress is s's progress panel, polling for s's choice, or for c when
// s has none.
func newProgress(s setup.State, c choice) *progressView {
	// The sidecar's own choice wins, so a page opened without the query
	// still polls with it: once a clone fails, the sidecar forgets it, and
	// the poll's query is all that can select it again. One that breaks
	// §12.10's rules is left out, since the poll would only answer 422.
	if ch := s.Choice; ch != nil && validSlug(ch.Workspace) && validSlug(ch.Project) && validView(ch.View) {
		c = choice{Workspace: ch.Workspace, Project: ch.Project, View: ch.View}
	}
	pv := &progressView{StatusURL: statusURL(c), Workspace: c.Workspace, Project: c.Project, View: c.View}
	if s.Progress != nil {
		pv.HasProgress = true
		pv.Step = s.Progress.Step
		pv.Done, pv.Total = s.Progress.ChangesDone, s.Progress.ChangesTotal
	}
	return pv
}

// panel is the content of #setup for the sidecar's state, Cloning or
// Unconfigured, as the full page and GET /setup/status show it, with the
// status of its answer. Its caller handles Ready.
func (su *setupUI) panel(ctx context.Context, s setup.State, c choice) (int, setupPanel, error) {
	if s.Phase == setup.Cloning {
		return http.StatusOK, setupPanel{Progress: newProgress(s, c)}, nil
	}
	status, pv, err := su.picker(ctx, c, s.LastFailure)
	if err != nil {
		return 0, setupPanel{}, err
	}
	return status, setupPanel{Picker: pv}, nil
}

// stateProblem answers a SetupState that failed: the problem alone, as the
// full page or as #setup's content.
func (su *setupUI) stateProblem(w http.ResponseWriter, r *http.Request, err error, c choice) error {
	status, p, err := listProblem(err, pageURL(c), SetupHome.URL().String())
	if err != nil {
		return err
	}
	return su.answer(w, r, status, setupPanel{Problem: p})
}

// answer renders panel with status: the full page, or for htmx the content
// of #setup.
func (su *setupUI) answer(w http.ResponseWriter, r *http.Request, status int, panel setupPanel) error {
	if isFragment(r) {
		return render(w, su.tmpl, status, "setup-panel", panel)
	}
	return su.page(w, status, panel)
}

// page renders the full setup page with panel in #setup.
func (su *setupUI) page(w http.ResponseWriter, status int, panel setupPanel) error {
	return render(w, su.tmpl, status, "setup-page", setupPage{
		HTMXConfig: htmxConfig,
		HomeURL:    SetupHome.URL().String(),
		Panel:      panel,
	})
}

// seeOther answers 303 to to, with no body.
func seeOther(w http.ResponseWriter, to string) error {
	h := w.Header()
	h.Set("Location", to)
	h.Add("Vary", "HX-Request")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusSeeOther)
	return nil
}

// home serves GET /setup[?workspace=<ws>[&project=<p>[&view=<v>]]]: the full
// page. Unconfigured, it shows the last failure and the picker, with the
// lists of the query's choice; Cloning, the progress panel; Ready, the ready
// function, then a 303 to the editor, or its failure.
func (su *setupUI) home(w http.ResponseWriter, r *http.Request) error {
	c, err := readChoice(r, 0)
	if err != nil {
		return err
	}
	return su.fullPage(w, r, c)
}

// fullPage is GET /setup for c.
func (su *setupUI) fullPage(w http.ResponseWriter, r *http.Request, c choice) error {
	s, err := su.state(r.Context())
	if err != nil {
		status, p, err := listProblem(err, pageURL(c), SetupHome.URL().String())
		if err != nil {
			return err
		}
		return su.page(w, status, setupPanel{Problem: p})
	}
	if s.Phase == setup.Ready {
		// The ready function runs here too, not only in the poll: the
		// editor's routes send a browser in setup mode back to /setup, so
		// a bare 303 to / would loop until a poll happened to switch.
		return su.finish(w, r, s, c, true)
	}
	status, panel, err := su.panel(r.Context(), s, c)
	if err != nil {
		return err
	}
	return su.page(w, status, panel)
}

// projects serves GET /setup/projects?workspace=<ws>: the projects fragment
// for htmx, the full page otherwise.
func (su *setupUI) projects(w http.ResponseWriter, r *http.Request) error {
	c, err := readChoice(r, 1)
	if err != nil {
		return err
	}
	c.Project, c.View = "", ""
	if !isFragment(r) {
		return su.fullPage(w, r, c)
	}
	status, pv, err := su.projectList(r.Context(), c)
	if err != nil {
		return err
	}
	return render(w, su.tmpl, status, "setup-projects", pv)
}

// views serves GET /setup/views?workspace=<ws>&project=<p>: the views
// fragment for htmx, the full page otherwise.
func (su *setupUI) views(w http.ResponseWriter, r *http.Request) error {
	c, err := readChoice(r, 2)
	if err != nil {
		return err
	}
	if !isFragment(r) {
		return su.fullPage(w, r, c)
	}
	status, vv, err := su.viewList(r.Context(), c, "", false)
	if err != nil {
		return err
	}
	return render(w, su.tmpl, status, "setup-views", vv)
}

// clone serves POST /setup/clone: it starts the clone of the form's choice
// and answers with the progress panel, as #setup's content.
func (su *setupUI) clone(w http.ResponseWriter, r *http.Request) error {
	c, err := readCloneForm(r)
	if err != nil {
		return err
	}
	var s setup.State
	err = su.call(r.Context(), func(ctx context.Context) error {
		var err error
		s, err = su.client.StartClone(ctx, c.Workspace, c.Project, c.View)
		return err
	})
	if err == nil {
		if s.Phase == setup.Ready {
			return redirect(w, Home.URL().String())
		}
		return render(w, su.tmpl, http.StatusOK, "setup-panel", setupPanel{Progress: newProgress(s, c)})
	}
	var se *setup.Error
	if errors.As(err, &se) {
		switch se.Reason {
		case setup.SetupInProgress:
			pv := newProgress(setup.State{}, choice{})
			pv.Note = inProgressText
			return render(w, su.tmpl, http.StatusConflict, "setup-panel", setupPanel{Progress: pv})
		case setup.AlreadyConfigured:
			return redirect(w, Home.URL().String())
		case setup.InvalidArgument:
			return renderError(w, r, su.tmpl, http.StatusUnprocessableEntity, errorView{
				Title:   http.StatusText(http.StatusUnprocessableEntity),
				Message: se.Message,
				HomeURL: SetupHome.URL().String(),
			})
		}
	}
	status, p, err := listProblem(err, pageURL(c), pageURL(choice{Workspace: c.Workspace, Project: c.Project}))
	if err != nil {
		return err
	}
	return render(w, su.tmpl, status, "setup-panel", setupPanel{Problem: p})
}

// status serves GET /setup/status, which the progress panel polls: Cloning,
// the progress; Ready, the ready function, then the editor; Unconfigured,
// the failure and the picker, with the query's choice selected, which stops
// the poll. It is the content of #setup for htmx, and the full page
// otherwise.
func (su *setupUI) status(w http.ResponseWriter, r *http.Request) error {
	c, err := readChoice(r, 0)
	if err != nil {
		return err
	}
	s, err := su.state(r.Context())
	if err != nil {
		return su.stateProblem(w, r, err, c)
	}
	if s.Phase != setup.Ready {
		status, panel, err := su.panel(r.Context(), s, c)
		if err != nil {
			return err
		}
		return su.answer(w, r, status, panel)
	}
	return su.finish(w, r, s, c, false)
}

// finish answers a request that found the sidecar Ready: it runs the ready
// function and sends the browser to the editor, with HX-Redirect for an htmx
// fragment request and a 303 otherwise. When the ready function fails, it
// shows the failure in the progress panel instead, whose poll tries again.
// full makes both answers the full page's: the page, and a 303.
func (su *setupUI) finish(w http.ResponseWriter, r *http.Request, s setup.State, c choice, full bool) error {
	if err := su.ready(r.Context()); err != nil {
		pv := newProgress(s, c)
		pv.ReadyProblem = &setupProblem{
			Alert:   true,
			Message: readyFailedText,
			Detail:  err.Error(),
			Action:  &link{Label: "Retry", URL: statusURL(c)},
		}
		if full {
			return su.page(w, http.StatusOK, setupPanel{Progress: pv})
		}
		return su.answer(w, r, http.StatusOK, setupPanel{Progress: pv})
	}
	if !full && isFragment(r) {
		return redirect(w, Home.URL().String())
	}
	return seeOther(w, Home.URL().String())
}
