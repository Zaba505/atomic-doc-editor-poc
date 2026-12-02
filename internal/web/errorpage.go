package web

import (
	"errors"
	"html/template"
	"net/http"

	"github.com/z5labs/humus/hypermedia"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// bugNote ends every failure that isn't the client's, atomic's missing
// binary or its time limit (design §7).
const bugNote = "this is likely an editor bug; see the server log"

// errorView is the data of the error page and of its #flash fragment.
type errorView struct {
	Title   string     // http.StatusText of the status
	Message string     // a refusal's message, or ""
	Atomic  *atomicErr // atomic's own words, when atomic failed
	Note    string     // what to do next, or ""
	HomeURL string
}

// atomicErr is the data of the "atomic-error" partial: a *repo.Error as the
// user sees it (D16). html/template escapes every field.
type atomicErr struct {
	Message string   // the last ✗ line
	Stages  []string // the earlier ✗ lines
	Hint    string
	Note    string
}

// newAtomicErr is e as the "atomic-error" partial shows it, with the advice
// for its Kind (design §7).
func newAtomicErr(e *repo.Error) *atomicErr {
	a := &atomicErr{Message: e.Message, Stages: e.Stages, Hint: e.Hint, Note: bugNote}
	switch e.Kind {
	case repo.Unavailable:
		a.Note = "the sidecar isn't answering; check that atomicd is running and that DOCEDIT_ATOMICD_SOCKET names its socket"
	case repo.Timeout:
		a.Note = "atomic took longer than its time limit; try again"
	}
	return a
}

// ErrorPage answers every error the Site answers (design §7, Failure
// rendering):
//   - a *hypermedia.RequestError keeps its Status and shows only that
//     status's text, never Err's, so a 404 doesn't tell a hidden path from a
//     missing one (§4.2); the session's 403 also tells the user to open the
//     link printed in the terminal, and setup mode's 409 that setup isn't
//     finished;
//   - a *repo.Error, wrapped or not, is a 500 that shows atomic's message,
//     stages and hint, with advice for its Kind;
//   - anything else is a 500 that shows none of its text.
//
// An htmx request gets a fragment retargeted into #flash; any other request
// gets a full page with a link home. Either is sent with
// Cache-Control: no-store. ErrorPage keeps no state, parsing its
// templates on each call, and logs nothing: the Site records the error.
func ErrorPage(w http.ResponseWriter, r *http.Request, err error) error {
	tmpl, perr := parseTemplates()
	if perr != nil {
		return perr
	}
	status := http.StatusInternalServerError
	view := errorView{HomeURL: Home.URL().String()}
	var reqErr *hypermedia.RequestError
	var atomic *repo.Error
	switch {
	case errors.As(err, &reqErr):
		if reqErr.Status >= 400 && reqErr.Status <= 599 {
			status = reqErr.Status
		}
		switch {
		case errors.Is(reqErr, errNoSession):
			view.Message = noSessionMessage
		case errors.Is(reqErr, errSetupNotFinished):
			view.Message = setupNotFinishedMessage
		}
	case errors.As(err, &atomic):
		view.Atomic = newAtomicErr(atomic)
	default:
		view.Note = bugNote
	}
	view.Title = http.StatusText(status)
	return renderError(w, r, tmpl, status, view)
}

// renderError writes view with status: for htmx, the "flash-error"
// fragment, retargeted into #flash; otherwise the full "error-page". It sets
// Vary itself, because the Site drops the headers a handler set before it
// failed.
func renderError(w http.ResponseWriter, r *http.Request, tmpl *template.Template, status int, view errorView) error {
	if isFragment(r) {
		w.Header().Set("HX-Retarget", "#flash")
		w.Header().Set("HX-Reswap", "innerHTML")
		return render(w, tmpl, status, "flash-error", view)
	}
	return render(w, tmpl, status, "error-page", view)
}
