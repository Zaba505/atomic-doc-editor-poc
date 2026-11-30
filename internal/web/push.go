package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
)

// pushedTrigger is the HX-Trigger of a successful push: the viewbar reloads
// to show every pushed view's new push state.
const pushedTrigger = "views-changed"

// The push result's guidance for each refusal of atomic's (design §7). The
// Diverged guidance names the view, so it is built by divergedGuidance.
const (
	rejectedText        = "the remote refused the update, probably because it changed."
	rejectedPullText    = `Pull is out of scope here. First save and record every edit here (the changes panel must be empty; pull re-materializes the view and has no dirty-copy guard), then run "atomic pull" in a terminal, resolve, record, and Push again.`
	rejectedEntriesText = "Before you pull, record or restore these files:"
	authAdviceText      = `. Check it with "atomic identity whoami" and register it with "atomic identity register https://atomic.storage".`
	notFoundText        = `project not found, or not visible to your identity (atomic.storage answers 404 for private projects). Check DOCEDIT_PROJECT_URL and register your identity with "atomic identity register https://atomic.storage".`
	offlineText         = "couldn't reach the remote; retry later. The working copy is unchanged; only recorded changes were involved."
	pushFailedText      = "The push failed:"
	noPushViewProblem   = "the form doesn't say which view to push; close it and open Push… again"
)

// chainLink is one view of the confirmation's chain: its name, its scope and
// its push state.
type chainLink struct {
	Name, Scope string
	Push        pushView
}

// pushConfirm is the data of the push-confirm template.
type pushConfirm struct {
	URL        string // POST /push
	View       string
	Lead       string // "Push view <v> to origin (<url>) as <identity>."
	Chain      []chainLink
	Draft      bool   // the current view's scope is draft
	Unrecorded string // the unrecorded-edits sentence, or ""
	NoIdentity bool
	NoOrigin   bool
	CanPush    bool
}

// newPushConfirm is plan as the confirmation shows it.
func newPushConfirm(plan editor.PushPlan) pushConfirm {
	c := pushConfirm{
		URL:        Push.URL().String(),
		View:       plan.View,
		Lead:       pushLead(plan),
		Chain:      make([]chainLink, 0, len(plan.Chain)),
		Unrecorded: unrecordedSentence(plan.Unrecorded),
		NoIdentity: plan.Identity == nil,
		NoOrigin:   plan.Origin == nil,
		CanPush:    plan.Identity != nil && plan.Origin != nil,
	}
	for _, v := range plan.Chain {
		c.Chain = append(c.Chain, chainLink{Name: v.Name, Scope: v.Scope, Push: newPushView(v)})
		if v.Name == plan.View && v.Scope == "draft" {
			c.Draft = true
		}
	}
	return c
}

// pushLead is the confirmation's first sentence. It leaves out origin's URL
// when there is no origin, and the identity when there is none, since the
// dialog then says why Confirm is disabled.
func pushLead(plan editor.PushPlan) string {
	s := "Push view " + plan.View + " to origin"
	if plan.Origin != nil {
		s += " (" + plan.Origin.URL.String() + ")"
	}
	if plan.Identity != nil {
		s += " as " + plan.Identity.Name
	}
	return s + "."
}

// unrecordedSentence is the confirmation's warning about n unrecorded
// entries, or "" when there are none.
func unrecordedSentence(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 file has unrecorded edits; only recorded changes are pushed."
	}
	return strconv.Itoa(n) + " files have unrecorded edits; only recorded changes are pushed."
}

// pushConfirmView serves GET /push: the push-confirm template for htmx, the
// full page with it in #dialog otherwise.
func (u *ui) pushConfirmView(w http.ResponseWriter, r *http.Request) error {
	if !isFragment(r) {
		page, err := u.fullPage(r, nil, false)
		if err != nil {
			return u.fail(w, r, err)
		}
		plan, err := u.editor.PushPlan(r.Context())
		if err != nil {
			return u.fail(w, r, err)
		}
		c := newPushConfirm(plan)
		page.PushDialog = &c
		return render(w, u.tmpl, http.StatusOK, "page", page)
	}
	plan, err := u.editor.PushPlan(r.Context())
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "push-confirm", newPushConfirm(plan))
}

// pushResult is the data of the push-result template.
type pushResult struct {
	OK         bool
	Lines      []string // what the push did, or the guidance for why it didn't
	NoIdentity bool
	Blockers   []editor.Blocker // the files to record or restore before a pull
	Atomic     *atomicErr
}

// push serves POST /push: it pushes the form's view to origin and shows what
// happened in #dialog, as design §5.4 (Push) lays out.
func (u *ui) push(w http.ResponseWriter, r *http.Request) error {
	form, err := hypermedia.ReadForm(r, View)
	if err != nil {
		return err
	}
	if form.Problem(View) != nil {
		return u.pushAnswer(w, http.StatusUnprocessableEntity, pushResult{Lines: []string{noPushViewProblem}})
	}
	view := hypermedia.FieldFrom(form, View)
	pushed, err := u.editor.Push(r.Context(), editor.PushRequest{View: view})
	if err != nil {
		return u.pushError(w, r, view, err)
	}
	done := pushResult{OK: true, Lines: []string{"Pushed view " + pushed.View + " to origin as " + pushed.Identity.Name + "."}}
	switch {
	case pushed.Result.UpToDate:
		done.Lines = append(done.Lines, "Already up to date")
	case pushed.Result.Summary != "":
		done.Lines = append(done.Lines, pushed.Result.Summary)
	}
	w.Header().Set("HX-Trigger", pushedTrigger)
	return u.pushAnswer(w, http.StatusOK, done)
}

// pushAnswer renders the push-result template with status into #dialog.
func (u *ui) pushAnswer(w http.ResponseWriter, status int, res pushResult) error {
	w.Header().Set("HX-Retarget", "#dialog")
	w.Header().Set("HX-Reswap", "innerHTML")
	return render(w, u.tmpl, status, "push-result", res)
}

// pushError answers a failed Push: ViewChanged is a 409 and NoIdentity a 422;
// a refusal of atomic's is a 502 with its guidance and atomic's own words;
// Busy and Locked are fail's 503; anything else is returned, for the
// ErrorPage. None of them sets HX-Trigger.
func (u *ui) pushError(w http.ResponseWriter, r *http.Request, view string, err error) error {
	var ref *editor.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	var res pushResult
	switch ref.Reason {
	case editor.ViewChanged:
		return u.pushAnswer(w, http.StatusConflict, pushResult{Lines: []string{ref.Message}})
	case editor.NoIdentity:
		return u.pushAnswer(w, http.StatusUnprocessableEntity, pushResult{NoIdentity: true})
	case editor.Diverged:
		res.Lines = []string{"the remote already has a view named " + view + " with a different scope or parent. Create a new view from this one and push that instead."}
	case editor.RemoteRejected:
		if len(ref.Entries) == 0 {
			res.Lines = []string{rejectedText + " " + rejectedPullText}
		} else {
			res.Lines = []string{rejectedText, rejectedEntriesText}
			res.Blockers = ref.Entries
		}
	case editor.Auth:
		res.Lines = []string{ref.Message + authAdviceText}
	case editor.RemoteNotFound:
		res.Lines = []string{notFoundText}
	case editor.Offline:
		res.Lines = []string{offlineText}
	case editor.PushFailed:
		res.Lines = []string{pushFailedText}
	default:
		return u.fail(w, r, err)
	}
	if ref.Atomic == nil {
		// No words of atomic's to show, so the refusal's own message stands
		// in for them, and PushFailed's "The push failed:" isn't left
		// dangling.
		res.Lines = append(res.Lines, ref.Message)
		return u.pushAnswer(w, http.StatusBadGateway, res)
	}
	res.Atomic = newAtomicErr(ref.Atomic)
	// atomic refused the push, so this isn't the editor's bug; the notes for
	// a missing binary and a time limit still apply.
	if res.Atomic.Note == bugNote {
		res.Atomic.Note = ""
	}
	return u.pushAnswer(w, http.StatusBadGateway, res)
}
