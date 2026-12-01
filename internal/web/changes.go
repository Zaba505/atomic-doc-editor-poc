package web

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// Message is the record form's message field, which POST /changes reads
// with View (design §5.1, §8.2). Its paths are read from r.PostForm, since
// a field refuses repeated names.
var Message = hypermedia.Field[string]("message").Required().Pattern(regexp.MustCompile(`\S`)).MaxLength(maxMessageRunes)

// maxMessageRunes is the longest record message, in runes (§8.2).
const maxMessageRunes = 1000

// pathField is the name of the record form's checkboxes, one per path.
const pathField = "path"

// recordedTrigger is the HX-Trigger of a record. It has no changes-changed,
// because the response already replaces #changes.
const recordedTrigger = "tree-changed, file-changed, views-changed"

// recordedRefreshTrigger is the HX-Trigger of a record whose fresh panel
// couldn't be read: the panel reloads itself instead.
const recordedRefreshTrigger = recordedTrigger + ", changes-changed"

// The problems of a record form that the handler finds before Record runs.
// None of them repeats the message; a path problem names its path, and is
// only ever rendered, by html/template, never put in an error.
const (
	noMessageProblem   = "enter a message for the change"
	longMessageProblem = "a message may hold at most 1000 characters"
	nulMessageProblem  = "a message can't contain a NUL character"
	twoMessagesProblem = "the form sent more than one message"
	noPathProblem      = "select at least one file to record"
	hiddenPathProblem  = "managed by Atomic: record it with the CLI"
	badPathProblem     = "not a path the editor can record"
)

// changesView is the data of the changes fragment.
type changesView struct {
	URL          string // GET and POST /changes
	View         string // the current view
	FormView     string // the form's hidden view: View, or the view a re-rendered form was submitted on
	Entries      []changeEntry
	AddedWarning bool
	Message      string // the message the form keeps, or ""
	Problem      *panelProblem
}

// changeEntry is one entry of the changes panel.
type changeEntry struct {
	Path, Code string
	Advice     string // what to do with an entry that isn't recordable, or ""
	Box        bool   // the entry has a checkbox: it is recordable
	Checked    bool
}

// panelProblem is why the panel was re-rendered rather than recorded: the
// form's problems or a refusal's message, and the paths behind a refusal.
type panelProblem struct {
	Messages []string
	Blockers []editor.Blocker
}

// newChangesView is cv as the panel shows it, with the recordable entries
// among checked ticked, and message kept in the form.
func newChangesView(cv editor.ChangesView, checked []string, message string) changesView {
	v := changesView{
		URL:          Changes.URL().String(),
		View:         cv.View,
		FormView:     cv.View,
		AddedWarning: cv.AddedWarning,
		Message:      message,
		Entries:      make([]changeEntry, 0, len(cv.Entries)),
	}
	for _, e := range cv.Entries {
		ce := changeEntry{
			Path:    e.Path,
			Code:    e.Code,
			Box:     e.Recordable,
			Checked: e.Recordable && slices.Contains(checked, e.Path),
		}
		// A recordable entry's advice is "record it first", which the
		// panel itself offers.
		if !e.Recordable {
			ce.Advice = e.Advice
		}
		v.Entries = append(v.Entries, ce)
	}
	return v
}

// changes serves GET /changes: the changes fragment for htmx, the full page
// otherwise, with no file open and no box ticked.
func (u *ui) changes(w http.ResponseWriter, r *http.Request) error {
	if !isFragment(r) {
		return u.home(w, r)
	}
	cv, err := u.editor.Changes(r.Context())
	if err != nil {
		return u.fail(w, r, err)
	}
	return render(w, u.tmpl, http.StatusOK, "changes", newChangesView(cv, nil, ""))
}

// recordForm is the record form as POST sent it: the raw message, so a
// re-render keeps it, the view, and the paths, deduplicated, in the order
// they were sent.
type recordForm struct {
	message, view string
	paths         []string
}

// recordedView is the data of a successful record's response.
type recordedView struct {
	Changes *changesView // the fresh panel, or nil when it couldn't be read
	Hash    string       // the first 12 characters of the change's hash
	Message string
	View    string
	Files   string // "1 file" or "<n> files"
	Authors string // the change's authors' names, or the sidecar's identity when it has none
}

// record serves POST /changes: it records the ticked files as one change
// and answers with a fresh panel and the flash, as design §5.4 (Record a
// change) lays out. A form or a refusal re-renders the panel.
func (u *ui) record(w http.ResponseWriter, r *http.Request) error {
	form, err := hypermedia.ReadForm(r, Message, View)
	if err != nil {
		return err
	}
	// The view is a hidden field the panel rendered, so its problem is the
	// client's error. Its FieldError holds no value: View has no rule that
	// quotes one.
	if prob := form.Problem(View); prob != nil {
		return &hypermedia.RequestError{Status: http.StatusBadRequest, Param: prob.Field, Err: prob}
	}
	f := recordForm{
		message: form.Raw(Message),
		view:    hypermedia.FieldFrom(form, View),
		paths:   dedupe(r.PostForm[pathField]),
	}

	// Message's FieldError quotes the value, so only its Rule is read here,
	// and it never becomes an error the Site would log.
	var problems []string
	if prob := form.Problem(Message); prob != nil {
		problems = append(problems, messageProblem(prob.Rule))
	}
	if strings.ContainsRune(f.message, 0) {
		problems = append(problems, nulMessageProblem)
	}
	if len(f.paths) == 0 {
		problems = append(problems, noPathProblem)
	}
	paths := make([]workspace.Path, 0, len(f.paths))
	for _, raw := range f.paths {
		p, err := workspace.ParsePath(raw)
		switch {
		case errors.Is(err, workspace.ErrHidden):
			problems = append(problems, raw+": "+hiddenPathProblem)
		case err != nil:
			problems = append(problems, raw+": "+badPathProblem)
		default:
			paths = append(paths, p)
		}
	}
	if len(problems) > 0 {
		return u.rerender(w, r, http.StatusUnprocessableEntity, f, &panelProblem{Messages: problems})
	}

	rec, err := u.editor.Record(r.Context(), editor.RecordRequest{
		View:    f.view,
		Message: hypermedia.FieldFrom(form, Message),
		Paths:   paths,
	})
	if err != nil {
		return u.recordError(w, r, f, err)
	}
	done := recordedView{
		Hash:    shortHash(rec.Hash),
		Message: rec.Message,
		View:    rec.View,
		Files:   fileCount(len(rec.Paths)),
		Authors: signedBy(rec.Authors),
	}
	cv, err := u.editor.Changes(r.Context())
	if err != nil {
		// The change is recorded, so the answer still says so. The panel
		// is left in place and reloads itself through changes-changed,
		// whose own request answers Changes' error, so it isn't lost.
		w.Header().Set("HX-Reswap", "none")
		w.Header().Set("HX-Trigger", recordedRefreshTrigger)
		return render(w, u.tmpl, http.StatusOK, "recorded", done)
	}
	panel := newChangesView(cv, nil, "")
	done.Changes = &panel
	w.Header().Set("HX-Trigger", recordedTrigger)
	return render(w, u.tmpl, http.StatusOK, "recorded", done)
}

// recordError answers a failed Record: a refusal about the selection is a
// 422 re-render, and ViewChanged a 409 one; a
// Busy or Locked refusal is the 503 into #flash; anything else is returned,
// for the ErrorPage.
func (u *ui) recordError(w http.ResponseWriter, r *http.Request, f recordForm, err error) error {
	var ref *editor.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	switch ref.Reason {
	case editor.NothingSelected, editor.EmptyFile, editor.ConflictMarkers, editor.NotRecordable, editor.NothingToRecord:
		return u.rerender(w, r, http.StatusUnprocessableEntity, f, &panelProblem{Messages: []string{ref.Message}, Blockers: ref.Entries})
	case editor.ViewChanged:
		return u.rerender(w, r, http.StatusConflict, f, &panelProblem{Messages: []string{ref.Message}})
	}
	return u.fail(w, r, err)
}

// rerender answers with status and the panel from a fresh Changes call,
// keeping f's message, ticked boxes and view, and showing prob. The form
// keeps the view it was submitted on, so that after a ViewChanged a second
// Record is refused again rather than recording onto the new view unseen.
func (u *ui) rerender(w http.ResponseWriter, r *http.Request, status int, f recordForm, prob *panelProblem) error {
	cv, err := u.editor.Changes(r.Context())
	if err != nil {
		return u.fail(w, r, err)
	}
	view := newChangesView(cv, f.paths, f.message)
	view.FormView = f.view
	view.Problem = prob
	return render(w, u.tmpl, status, "changes", view)
}

// messageProblem is what the panel says about a message that broke rule.
func messageProblem(rule hypermedia.Rule) string {
	switch rule {
	case hypermedia.TooLong:
		return longMessageProblem
	case hypermedia.Repeated:
		return twoMessagesProblem
	}
	return noMessageProblem
}

// dedupe is values without exact duplicates, in the order they came.
func dedupe(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// sidecarIdentity names the signer before the first record of a run, when
// the editor has no change to read an author from (sidecar design §4.6).
const sidecarIdentity = "the sidecar's identity"

// signedBy is the names of authors, joined with ", ", or sidecarIdentity
// when there are none.
func signedBy(authors []repo.Author) string {
	if len(authors) == 0 {
		return sidecarIdentity
	}
	names := make([]string, 0, len(authors))
	for _, a := range authors {
		names = append(names, a.Name)
	}
	return strings.Join(names, ", ")
}

// shortHash is the first 12 characters of a change's hash, as the flash
// shows it.
func shortHash(hash string) string {
	if r := []rune(hash); len(r) > 12 {
		return string(r[:12])
	}
	return hash
}

// fileCount is "1 file" or "<n> files".
func fileCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return strconv.Itoa(n) + " files"
}
