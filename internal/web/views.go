package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// NewView is the path of the new-view form, which GET renders into #dialog.
// §5.1 has no route for it, so #24 adds it, as GET /push is the push dialog.
var NewView = Views.Lit("new")

// The fields of the viewbar's switch form and of the new-view form (design
// §5.1). From is the hidden current view both forms carry; OpenField is the
// editor's #open-path, which both include, and which is optional.
var (
	From       = hypermedia.Field[string]("from").Required()
	To         = hypermedia.Field[string]("to").Required()
	OpenField  = hypermedia.Field[string]("open")
	ViewName   = hypermedia.Field[string]("name").Required().MaxLength(maxViewNameRunes)
	SwitchToIt = hypermedia.Field[bool]("switch")
)

// maxViewNameRunes is the longest view name the new-view form accepts.
const maxViewNameRunes = 100

// The problems of a new-view form that the handler finds before CreateView
// runs. None of them repeats the name.
const (
	noNameProblem      = "enter a name for the view"
	longNameProblem    = "a view name may hold at most 100 characters"
	twoNamesProblem    = "the form sent more than one name"
	noFromProblem      = "the form doesn't say which view it was opened on; close it and open New view… again"
	badSwitchProblem   = "the form sent the switch box more than once"
	invalidNameProblem = `a view name is 1 to 100 of A-Z, a-z, 0-9, '.', '_' and '-', starts with a letter or digit, doesn't end with '.', and doesn't contain ".."`
)

// needsReindexText is the banner of a status that reports a stale file
// index, after atomic's own hint (atomic-cli/src/commands/status.rs).
const needsReindexText = `Atomic reports a stale file index, so some files may show as modified. Run "atomic status --reindex" in `

// The values of pushView.State, one for each editor.PushState.
const (
	pushUnknown   = "unknown"
	pushPushed    = "pushed"
	pushUnpushed  = "unpushed"
	pushLocalOnly = "local-only"
)

// pushView is the data of the shared push-state template: P(V), and N when
// it is unpushed.
type pushView struct {
	State string
	N     int
}

// newPushView is v's push state as the push-state template shows it.
func newPushView(v editor.ViewInfo) pushView {
	switch v.Push {
	case editor.PushStatePushed:
		return pushView{State: pushPushed}
	case editor.PushStateUnpushed:
		return pushView{State: pushUnpushed, N: v.Unpushed}
	case editor.PushStateLocalOnly:
		return pushView{State: pushLocalOnly}
	}
	return pushView{State: pushUnknown}
}

// viewOption is one option of the viewbar's select.
type viewOption struct {
	Name, Scope, Parent string
	Current             bool
	Push                pushView
}

// signerView is one author on the identity line.
type signerView struct {
	Name, Email string
}

// viewbarView is the data of the viewbar fragment.
type viewbarView struct {
	URL       string // its own refresh: /views, or /views?all=true
	SwitchURL string
	NewURL    string
	PushURL   string
	ToggleURL string // Show all views, or Show fewer views
	All       bool
	Current   string
	Options   []viewOption
	Push      *pushView    // the current view's push state, or nil when it isn't listed
	Signers   []signerView // the last recorded change's authors; empty before the first record (sidecar design §4.6)
}

// newViewbarView is o as the viewbar shows it.
func newViewbarView(o editor.Overview) viewbarView {
	v := viewbarView{
		URL:       Views.URL().String(),
		SwitchURL: CurrentView.URL().String(),
		NewURL:    NewView.URL().String(),
		PushURL:   Push.URL().String(),
		ToggleURL: Views.URL().With(AllViews, true).String(),
		All:       o.AllViews,
		Current:   o.Current,
		Options:   make([]viewOption, 0, len(o.Views)),
	}
	if o.AllViews {
		v.URL, v.ToggleURL = v.ToggleURL, v.URL
	}
	for _, info := range o.Views {
		opt := viewOption{
			Name:    info.Name,
			Scope:   info.Scope,
			Parent:  info.Parent,
			Current: info.Name == o.Current,
			Push:    newPushView(info),
		}
		if opt.Current && v.Push == nil {
			push := opt.Push
			v.Push = &push
		}
		v.Options = append(v.Options, opt)
	}
	for _, a := range o.Authors {
		v.Signers = append(v.Signers, signerView{Name: a.Name, Email: a.Email})
	}
	return v
}

// viewsBanner is what an Overview adds to #banner.
type viewsBanner struct {
	NeedsReindex string // the needs-reindex text, or ""
}

// newViewsBanner is o's part of #banner: the needs-reindex text, naming
// workDir.
func newViewsBanner(o editor.Overview, workDir string) viewsBanner {
	var b viewsBanner
	if o.NeedsReindex {
		b.NeedsReindex = needsReindexText + workDir + " to rebuild it."
	}
	return b
}

// notices is what a switch redirect asks the page to say.
type notices struct {
	Switched string // "Switched from <switched> to <current>", or ""
	Closed   string // "<closed> isn't in view <current>", or ""
}

// readNotices reads switched and closed from r's query and keeps only what
// o vouches for: a switched that is exactly one of o's view names, and a
// closed that ParsePath accepts. A query they can't be read from shows
// neither.
func readNotices(r *http.Request, o editor.Overview) notices {
	var n notices
	if from, err := hypermedia.QueryFrom(r, Switched); err == nil && from != "" {
		for _, v := range o.Views {
			if v.Name == from {
				n.Switched = "Switched from " + from + " to " + o.Current
				break
			}
		}
	}
	if closed, err := hypermedia.QueryFrom(r, Closed); err == nil && closed != "" {
		if p, err := workspace.ParsePath(closed); err == nil {
			n.Closed = p.String() + " isn't in view " + o.Current
		}
	}
	return n
}

// views serves GET /views: the viewbar for htmx, the full page otherwise,
// either with every view when all is set.
func (u *ui) views(w http.ResponseWriter, r *http.Request) error {
	all, err := hypermedia.QueryFrom(r, AllViews)
	if err != nil {
		return err
	}
	if !isFragment(r) {
		page, err := u.fullPage(r, nil, all)
		if err != nil {
			return u.fail(w, r, err)
		}
		return render(w, u.tmpl, http.StatusOK, "page", page)
	}
	o, err := u.editor.Overview(r.Context(), all)
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "viewbar", newViewbarView(o))
}

// newViewForm is the data of the view-new form.
type newViewForm struct {
	URL      string
	From     string
	Name     string
	Switch   bool
	Problems []string
}

// newView serves GET /views/new: the view-new form for htmx, the full page
// with it in #dialog otherwise.
func (u *ui) newView(w http.ResponseWriter, r *http.Request) error {
	if !isFragment(r) {
		page, err := u.fullPage(r, nil, false)
		if err != nil {
			return u.fail(w, r, err)
		}
		page.Dialog = &newViewForm{URL: Views.URL().String(), From: page.Viewbar.Current, Switch: true}
		return render(w, u.tmpl, http.StatusOK, "page", page)
	}
	o, err := u.editor.Overview(r.Context(), false)
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "view-new", newViewForm{URL: Views.URL().String(), From: o.Current, Switch: true})
}

// openFrom is the form's open field after ParsePath, or the zero Path when
// it is absent or ParsePath refuses it.
func openFrom(form *hypermedia.Form) workspace.Path {
	p, err := workspace.ParsePath(hypermedia.FieldFrom(form, OpenField))
	if err != nil {
		return workspace.Path{}
	}
	return p
}

// hiddenProblem is the 400 of a hidden field the page rendered: its problem
// is the client's error, not the user's.
func hiddenProblem(form *hypermedia.Form, fields ...hypermedia.AnyField) error {
	for _, field := range fields {
		if prob := form.Problem(field); prob != nil {
			return &hypermedia.RequestError{Status: http.StatusBadRequest, Param: prob.Field, Err: prob}
		}
	}
	return nil
}

// switchRedirect is where a switch from from sends the browser: the open
// file's page when it is still there, home with closed when it isn't, and
// home when no file was open.
func switchRedirect(from string, open workspace.Path, exists bool) string {
	switch {
	case open.String() != "" && exists:
		return File.URL(hypermedia.Arg(FilePath, open.String())).With(Switched, from).String()
	case open.String() != "":
		return Home.URL().With(Switched, from).With(Closed, open.String()).String()
	}
	return Home.URL().With(Switched, from).String()
}

// redirect answers 200 with an empty body and HX-Redirect: to, so htmx
// navigates the whole page.
func redirect(w http.ResponseWriter, to string) error {
	h := w.Header()
	h.Set("HX-Redirect", to)
	h.Add("Vary", "HX-Request")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	return nil
}

// viewbarStaleNote ends the flash of a create whose fresh viewbar couldn't
// be read.
const viewbarStaleNote = "the viewbar couldn't be refreshed; reload to see the new view"

// viewProblem is the data of the view-problem fragment, which #flash shows.
type viewProblem struct {
	Message  string
	Note     string // what to do next, or ""
	Blockers []editor.Blocker
	Atomic   *atomicErr
}

// flash renders data with the template name and status, retargeted into
// #flash.
func (u *ui) flash(w http.ResponseWriter, status int, name string, data any) error {
	w.Header().Set("HX-Retarget", "#flash")
	w.Header().Set("HX-Reswap", "innerHTML")
	return render(w, u.tmpl, status, name, data)
}

// switchView serves PUT /views/current: it switches the working copy to the
// form's view and sends the browser to a fresh page, as design §5.4 (Select a
// view) lays out.
func (u *ui) switchView(w http.ResponseWriter, r *http.Request) error {
	form, err := hypermedia.ReadForm(r, From, To, OpenField)
	if err != nil {
		return err
	}
	if err := hiddenProblem(form, From, To); err != nil {
		return err
	}
	req := editor.SwitchRequest{
		From: hypermedia.FieldFrom(form, From),
		To:   hypermedia.FieldFrom(form, To),
		Open: openFrom(form),
	}
	sw, err := u.editor.SwitchView(r.Context(), req)
	if err != nil {
		return u.switchError(w, r, req.To, err)
	}
	if req.From == req.To {
		return u.flash(w, http.StatusOK, "view-ok", "already on view "+req.To)
	}
	return redirect(w, switchRedirect(req.From, req.Open, sw.OpenExists))
}

// switchError answers a failed SwitchView: Dirty and ViewChanged are a 409,
// ViewNotFound a 422, and a *editor.SwitchFailed a 500, each into #flash;
// Busy and Locked are fail's 503; anything else is returned, for the
// ErrorPage.
func (u *ui) switchError(w http.ResponseWriter, r *http.Request, to string, err error) error {
	var failed *editor.SwitchFailed
	if errors.As(err, &failed) {
		return u.flash(w, http.StatusInternalServerError, "view-problem", switchFailedProblem("The switch to "+to+" failed; ", ".", failed))
	}
	var ref *editor.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	switch ref.Reason {
	case editor.Dirty:
		return u.flash(w, http.StatusConflict, "view-problem", viewProblem{
			Message:  "Can't switch to " + to + ": the working copy has unrecorded changes.",
			Blockers: ref.Entries,
		})
	case editor.ViewChanged:
		return u.flash(w, http.StatusConflict, "view-problem", viewProblem{Message: ref.Message})
	case editor.ViewNotFound:
		return u.flash(w, http.StatusUnprocessableEntity, "view-problem", viewProblem{Message: ref.Message})
	}
	return u.fail(w, r, err)
}

// switchFailedProblem is failed as the flash shows it: prefix, then the
// view the working copy is on and suffix, or the advice to reload when that
// is unknown, then atomic's own words when failed holds a *repo.Error.
func switchFailedProblem(prefix, suffix string, failed *editor.SwitchFailed) viewProblem {
	p := viewProblem{Message: prefix + "reload to see the current view" + suffix}
	if failed.Current != "" {
		p.Message = prefix + "the current view is " + failed.Current + suffix
	}
	var atomic *repo.Error
	if errors.As(failed.Err, &atomic) {
		p.Atomic = newAtomicErr(atomic)
	}
	return p
}

// createdView is the data of a create's response that didn't switch: the
// fresh viewbar, or nil when it couldn't be read, and the flash.
type createdView struct {
	Viewbar *viewbarView
	OK      bool // the flash is a success rather than "not switched"
	Flash   viewProblem
}

// createView serves POST /views: it creates a draft view from the current
// one and, when the form asks, switches to it, as design §5.4 (Create a view)
// lays out.
func (u *ui) createView(w http.ResponseWriter, r *http.Request) error {
	form, err := hypermedia.ReadForm(r, ViewName, From, SwitchToIt, OpenField)
	if err != nil {
		return err
	}
	f := newViewForm{
		URL:    Views.URL().String(),
		From:   hypermedia.FieldFrom(form, From),
		Name:   form.Raw(ViewName),
		Switch: hypermedia.FieldFrom(form, SwitchToIt),
	}
	// Every form problem re-renders the form. ViewName's FieldError quotes
	// the value, so only its Rule is read.
	if prob := form.Problem(ViewName); prob != nil {
		f.Problems = append(f.Problems, nameProblem(prob.Rule))
	} else if err := repo.ValidNewViewName(f.Name); err != nil {
		f.Problems = append(f.Problems, invalidNameProblem)
	}
	if form.Problem(From) != nil {
		f.Problems = append(f.Problems, noFromProblem)
	}
	if form.Problem(SwitchToIt) != nil {
		f.Problems = append(f.Problems, badSwitchProblem)
	}
	if len(f.Problems) > 0 {
		return u.dialog(w, f)
	}
	open := openFrom(form)

	cv, err := u.editor.CreateView(r.Context(), editor.CreateViewRequest{From: f.From, Name: f.Name, Switch: f.Switch})
	if err != nil {
		return u.createError(w, r, f, err)
	}
	if cv.Switched {
		// The new view is seeded from From, so the open file is in it.
		return redirect(w, switchRedirect(f.From, open, true))
	}

	done := createdView{OK: true, Flash: viewProblem{Message: createdMessage(cv)}}
	if cv.NotSwitched != nil {
		done = createdView{Flash: notSwitchedProblem(cv)}
	}
	o, err := u.editor.Overview(r.Context(), false)
	if err != nil {
		// The view is created, so the answer still says so, and says to
		// reload for a fresh viewbar. It sends no views-changed: the
		// viewbar's own refresh would most likely fail the same way, and
		// its error would replace this flash, the only word that the view
		// exists.
		done.Flash.Note = viewbarStaleNote
		w.Header().Set("HX-Reswap", "none")
		return render(w, u.tmpl, http.StatusOK, "view-created", done)
	}
	bar := newViewbarView(o)
	done.Viewbar = &bar
	return render(w, u.tmpl, http.StatusOK, "view-created", done)
}

// dialog answers a new-view form the handler refused with a 422 re-render
// of it, retargeted into #dialog.
func (u *ui) dialog(w http.ResponseWriter, f newViewForm) error {
	w.Header().Set("HX-Retarget", "#dialog")
	w.Header().Set("HX-Reswap", "innerHTML")
	return render(w, u.tmpl, http.StatusUnprocessableEntity, "view-new", f)
}

// createError answers a failed CreateView: InvalidViewName and ViewExists
// re-render the form, a 422 into #dialog; ViewChanged is a 409 into #flash;
// Busy and Locked are fail's 503; anything else is returned, for the
// ErrorPage.
func (u *ui) createError(w http.ResponseWriter, r *http.Request, f newViewForm, err error) error {
	var ref *editor.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	switch ref.Reason {
	case editor.InvalidViewName, editor.ViewExists:
		f.Problems = []string{ref.Message}
		return u.dialog(w, f)
	case editor.ViewChanged:
		return u.flash(w, http.StatusConflict, "view-problem", viewProblem{Message: ref.Message})
	}
	return u.fail(w, r, err)
}

// nameProblem is what the new-view form says about a name that broke rule.
func nameProblem(rule hypermedia.Rule) string {
	switch rule {
	case hypermedia.TooLong:
		return longNameProblem
	case hypermedia.Repeated:
		return twoNamesProblem
	}
	return noNameProblem
}

// createdMessage is the flash of a view created without a switch.
func createdMessage(cv editor.CreatedView) string {
	msg := "Created draft view " + cv.Name + " from " + cv.From
	if cv.SeededKnown {
		msg += " (seeded with " + changeCount(cv.Seeded) + ")"
	}
	return msg
}

// notSwitchedProblem is the flash of a view created but not switched to:
// why, from cv.NotSwitched.
func notSwitchedProblem(cv editor.CreatedView) viewProblem {
	prefix := "Created view " + cv.Name + "; not switched: "
	var failed *editor.SwitchFailed
	if errors.As(cv.NotSwitched, &failed) {
		return switchFailedProblem(prefix, "", failed)
	}
	var ref *editor.Refusal
	if errors.As(cv.NotSwitched, &ref) {
		if ref.Reason == editor.Dirty {
			return viewProblem{Message: prefix + "the working copy has unrecorded changes:", Blockers: ref.Entries}
		}
		return viewProblem{Message: prefix + ref.Message}
	}
	p := viewProblem{Message: prefix + "the switch couldn't be checked; reload to see the current view"}
	var atomic *repo.Error
	if errors.As(cv.NotSwitched, &atomic) {
		p.Atomic = newAtomicErr(atomic)
	}
	return p
}

// changeCount is "1 change" or "<n> changes".
func changeCount(n int) string {
	if n == 1 {
		return "1 change"
	}
	return strconv.Itoa(n) + " changes"
}
