package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"

	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The fields of the editor's form, which PUT /files/{path...} reads (design
// §5.1). Content isn't Required, so an empty textarea saves an empty file
// (D9). Base and View are hidden fields the editor rendered.
var (
	Content = hypermedia.Field[string]("content")
	Base    = hypermedia.Field[string]("base").Required().Pattern(regexp.MustCompile("^[0-9a-f]{64}$"))
	View    = hypermedia.Field[string]("view").Required()
)

// The read-only reasons of a document whose text editor.Open doesn't show
// (#15). Such a file renders its path and the reason, with no form.
const (
	notTextReason  = "binary or not UTF-8; not editable"
	tooLargeReason = "too large to edit here"
)

// The values of the fragment's data-buffer: B as the server rendered it
// (design §5.3). app.js sets B from it after every swap into #editor.
const (
	bufferSaved   = "saved"
	bufferUnsaved = "unsaved"
)

// savedTrigger is the HX-Trigger of a save that wrote the file.
const savedTrigger = "tree-changed, changes-changed"

// editorView is the data of the editor and editor-stale fragments.
type editorView struct {
	Path     string
	URL      string // the file's GET and PUT URL
	State    string // D(F), or "" when the fragment doesn't know it
	Code     string // F's status code, or ""
	EOL      string // "LF" or "CRLF", or "" when unknown
	BOM      string // "UTF-8" or "UTF-8 BOM", or "" when unknown
	Banners  []string
	Unshown  string // why no text is shown (binary, too large), or ""
	Readonly bool   // the textarea is readonly
	Save     bool   // the form has a Save button
	Text     string
	Base     string
	View     string
	Buffer   string // bufferSaved or bufferUnsaved
}

// fileURL is the URL of the file at p.
func fileURL(p workspace.Path) string {
	return File.URL(hypermedia.Arg(FilePath, p.String())).String()
}

// newEditorView is f, opened at p, as the editor shows it: the disk content,
// so B is saved.
func newEditorView(p workspace.Path, f editor.OpenFile) editorView {
	v := editorView{
		Path:     p.String(),
		URL:      fileURL(p),
		Code:     f.Code,
		Banners:  f.Banners,
		Readonly: !f.Editable,
		Save:     f.Editable,
		Text:     f.Doc.Text,
		Base:     f.Doc.Base,
		View:     f.View,
		Buffer:   bufferSaved,
	}
	if f.State != 0 {
		v.State = f.State.String()
	}
	if f.Doc.ReadOnly == notTextReason || f.Doc.ReadOnly == tooLargeReason {
		v.Unshown = f.Doc.ReadOnly
		v.Readonly, v.Save = true, false
		return v
	}
	v.EOL = "LF"
	if f.Doc.EOL == workspace.CRLF {
		v.EOL = "CRLF"
	}
	v.BOM = "UTF-8"
	if f.Doc.BOM {
		v.BOM = "UTF-8 BOM"
	}
	return v
}

// submittedView is the editor re-rendered around what the user submitted,
// with message as its banner: B stays unsaved, and the form keeps the
// submitted text, base and view. save says whether it keeps its Save button;
// without one, the textarea is readonly, since nothing typed into it could be
// saved.
func submittedView(p workspace.Path, s submission, message string, save bool) editorView {
	return editorView{
		Path:     p.String(),
		URL:      fileURL(p),
		Banners:  []string{message},
		Readonly: !save,
		Save:     save,
		Text:     s.content,
		Base:     s.base,
		View:     s.view,
		Buffer:   bufferUnsaved,
	}
}

// staleView is editor-stale: cur, the file as it is on disk now, holding the
// user's submitted text instead of cur's, so a second Save overwrites it
// (design §5.4). When cur is no longer editable, a second Save would only be
// refused, so the form keeps the text readonly, for copying, with no Save
// button, as the editor shows any file that isn't editable.
func staleView(p workspace.Path, cur editor.OpenFile, s submission) editorView {
	v := newEditorView(p, cur)
	v.Unshown = ""
	v.Text = s.content
	v.Buffer = bufferUnsaved
	return v
}

// submission is the editor's form as PUT sent it.
type submission struct {
	content, base, view string
}

// notFound is the 404 of a file path, the same whatever the reason, so no
// distinction leaks (design §4.2). err never names the path: it is a
// sentinel, or ParsePath's error, which never repeats its input. ErrorPage
// shows only the status's text, and the Site doesn't record a RequestError.
func notFound(err error) error {
	return &hypermedia.RequestError{Status: http.StatusNotFound, Param: "path", Err: err}
}

// filePath is the request's path parameter after workspace.ParsePath, or the
// 404 when ParsePath refuses it.
func filePath(r *http.Request) (workspace.Path, error) {
	p, err := workspace.ParsePath(hypermedia.ParamFrom(r, FilePath))
	if err != nil {
		return workspace.Path{}, notFound(err)
	}
	return p, nil
}

// fileError answers an error of Open or Save that isn't a refusal the
// handler re-renders: a path that isn't a regular file, or doesn't exist, is
// the 404; a Busy or Locked refusal is the 503 into #flash; anything else is
// returned, for the ErrorPage. A *repo.Error is never the 404, even when it
// wraps fs.ErrNotExist, because that is atomic's binary missing, not the
// file.
func (u *ui) fileError(w http.ResponseWriter, r *http.Request, err error) error {
	var atomic *repo.Error
	if !errors.As(err, &atomic) {
		switch {
		case errors.Is(err, workspace.ErrNotRegular):
			return notFound(workspace.ErrNotRegular)
		case errors.Is(err, fs.ErrNotExist):
			return notFound(fs.ErrNotExist)
		}
	}
	return u.fail(w, r, err)
}

// file serves GET /files/{path...}: the editor fragment for htmx, the full
// page with the file open otherwise.
func (u *ui) file(w http.ResponseWriter, r *http.Request) error {
	p, err := filePath(r)
	if err != nil {
		return err
	}
	f, err := u.editor.Open(r.Context(), p)
	if err != nil {
		return u.fileError(w, r, err)
	}
	view := newEditorView(p, f)
	if isFragment(r) {
		return render(w, u.tmpl, http.StatusOK, "editor", view)
	}
	tv, err := u.editor.Tree(r.Context())
	if err != nil {
		return u.fail(w, r, err)
	}
	page := u.page(newTreeView(tv))
	page.Editor = &view
	return render(w, u.tmpl, http.StatusOK, "page", page)
}

// save serves PUT /files/{path...}: it saves the editor's form and answers
// with the editor, as design §5.4 (Edit and save) lays out.
func (u *ui) save(w http.ResponseWriter, r *http.Request) error {
	p, err := filePath(r)
	if err != nil {
		return err
	}
	form, err := hypermedia.ReadForm(r, Content, Base, View)
	if err != nil {
		return err
	}
	if err := formProblem(form); err != nil {
		return err
	}
	s := submission{
		content: hypermedia.FieldFrom(form, Content),
		base:    hypermedia.FieldFrom(form, Base),
		view:    hypermedia.FieldFrom(form, View),
	}
	if int64(len(workspace.NormalizeNewlines(s.content))) > u.maxFileBytes {
		msg := fmt.Sprintf("too large to save: a file may hold at most %d bytes", u.maxFileBytes)
		return render(w, u.tmpl, http.StatusUnprocessableEntity, "editor", submittedView(p, s, msg, true))
	}

	f, err := u.editor.Save(r.Context(), editor.SaveRequest{Path: p, View: s.view, Base: s.base, Text: s.content})
	if err != nil {
		return u.saveError(w, r, p, s, err)
	}
	w.Header().Set("HX-Trigger", savedTrigger)
	return render(w, u.tmpl, http.StatusOK, "editor", newEditorView(p, f))
}

// formProblem is the 400 of a form whose fields broke a rule. Only the
// hidden fields have rules, and the editor rendered both, so a problem is
// the client's error rather than the user's.
func formProblem(form *hypermedia.Form) error {
	for _, field := range []hypermedia.AnyField{Base, View, Content} {
		if prob := form.Problem(field); prob != nil {
			return &hypermedia.RequestError{Status: http.StatusBadRequest, Param: prob.Field, Err: prob}
		}
	}
	return nil
}

// saveError answers a failed Save: a Stale refusal is editor-stale, a
// ViewChanged one the editor with its message, both 409; a NotEditable one
// is a 422 that keeps the text; anything else is fileError's.
func (u *ui) saveError(w http.ResponseWriter, r *http.Request, p workspace.Path, s submission, err error) error {
	var ref *editor.Refusal
	if !errors.As(err, &ref) {
		return u.fileError(w, r, err)
	}
	switch ref.Reason {
	case editor.Stale:
		if ref.Current == nil {
			return u.fail(w, r, err)
		}
		return render(w, u.tmpl, http.StatusConflict, "editor-stale", staleView(p, *ref.Current, s))
	case editor.ViewChanged:
		return render(w, u.tmpl, http.StatusConflict, "editor", submittedView(p, s, ref.Message, false))
	case editor.NotEditable:
		return render(w, u.tmpl, http.StatusUnprocessableEntity, "editor", submittedView(p, s, ref.Message, false))
	}
	return u.fail(w, r, err)
}
