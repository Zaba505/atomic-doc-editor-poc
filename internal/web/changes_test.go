package web_test

import (
	"embed"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// templates is the package's templates, embedded so that a test can find
// where a text is written without reading the disk at run time.
//
//go:embed templates/*.html
var templates embed.FS

// noIdentityText is design §7's missing-identity text, as a reader sees it.
const noIdentityText = "No Atomic identity: recording and pushing are disabled. Create one with " +
	"atomic identity new <name> --email <email> --set-default and register it with " +
	"atomic identity register https://atomic.storage."

var alice = &repo.Identity{Name: "alice", Email: "alice@example.com"}

// sampleChanges is the panel of design §5.2: recordable files, and one entry
// of each kind the panel can't record.
func sampleChanges() editor.ChangesView {
	return editor.ChangesView{
		View: "feature",
		Entries: []editor.ChangeEntry{
			{Path: "docs/guide.md", Code: "M", State: editor.FileUnrecorded, Recordable: true, Advice: "record it first"},
			{Path: "README.md", Code: "M", State: editor.FileUnrecorded, Recordable: true, Advice: "record it first"},
			{Path: "docs/notes.md", Code: "?", State: editor.FileUntracked, Advice: "move it out of the working copy, or add it to .atomicignore"},
			{Path: "docs/c.md", Code: "C", State: editor.FileConflicted, Advice: "resolve the markers and record"},
			{Path: "empty.txt", Code: "M", State: editor.FileUnrecorded, Advice: "add at least one line, then record"},
			{Path: ".vault/x.md", Code: "M", State: editor.FileUnrecorded, Advice: "managed by Atomic: record or restore it with the CLI"},
		},
		Identity: alice,
	}
}

var (
	changesRoot = regexp.MustCompile(`<section id="changes" ([^>]*)>`)
	checkbox    = regexp.MustCompile(`<input type="checkbox" name="path" value="([^"]*)"( checked)?>`)
	recordForm  = regexp.MustCompile(`<form class="record-form" ([^>]*)>`)
	entryItem   = regexp.MustCompile(`(?s)<li>(.*?)</li>`)
	problemDiv  = regexp.MustCompile(`(?s)<div class="problem" role="alert">(.*?)</div>`)
	flashDiv    = regexp.MustCompile(`(?s)<div id="flash" hx-swap-oob="true" aria-live="polite">(.*?)</div>`)
	anyTag      = regexp.MustCompile(`<[^>]*>`)
	messageBox  = regexp.MustCompile(`<input type="text" name="message" maxlength="1000" value="([^"]*)">`)
	openPath    = regexp.MustCompile(`<input type="hidden" id="open-path" name="open" value="([^"]*)">`)
)

// text is s with its tags removed and its entities decoded, as a reader
// sees it.
func text(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(anyTag.ReplaceAllString(s, ""))), " ")
}

// boxes maps each checkbox's path to whether it is checked.
func boxes(body string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range checkbox.FindAllStringSubmatch(body, -1) {
		out[html.UnescapeString(m[1])] = m[2] != ""
	}
	return out
}

// entries maps each entry's path to its text.
func entries(body string) map[string]string {
	out := make(map[string]string)
	for _, m := range entryItem.FindAllStringSubmatch(body, -1) {
		t := text(m[1])
		path, _, _ := strings.Cut(t, " ")
		out[path] = t
	}
	return out
}

// post sends POST /changes with fields, urlencoded, as htmx sends the record
// form.
func post(t *testing.T, h http.Handler, fields []field) *httptest.ResponseRecorder {
	t.Helper()
	v := url.Values{}
	for _, f := range fields {
		v.Add(f.name, f.value)
	}
	body := v.Encode()
	r := newRequest(t, http.MethodPost, "/changes", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ContentLength = int64(len(body))
	r.Body = io.NopCloser(strings.NewReader(body))
	return send(t, h, r)
}

// recordFields is a record form with message, the view feature and paths.
func recordFields(message string, paths ...string) []field {
	fields := []field{{"message", message}, {"view", "feature"}}
	for _, p := range paths {
		fields = append(fields, field{"path", p})
	}
	return fields
}

func TestChangesRoute(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges()}
	h := newSite(t, ed)

	t.Run("the fragment for htmx", func(t *testing.T) {
		w := serve(t, h, http.MethodGet, "/changes", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.True(t, strings.HasPrefix(body, `<section id="changes" `), body)
		attrs := changesRoot.FindStringSubmatch(body)[1]
		require.Contains(t, attrs, `hx-get="/changes"`)
		require.Contains(t, attrs, `hx-trigger="changes-changed from:body"`)
		require.Contains(t, attrs, `hx-swap="outerHTML"`)
	})

	t.Run("the full page otherwise", func(t *testing.T) {
		restore := map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}
		for _, headers := range []map[string]string{nil, restore} {
			w := serve(t, h, http.MethodGet, "/changes", headers)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			body := w.Body.String()
			require.True(t, isFullPage(body))
			require.Contains(t, body, `<nav id="tree"`)
			require.Equal(t, 1, strings.Count(body, `id="changes"`))
			require.Equal(t, serve(t, h, http.MethodGet, "/", nil).Body.String(), body)
		}
	})

	t.Run("the home and file pages hold the panel", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n")}
		h := newSite(t, ed)
		for _, target := range []string{"/", "/files/docs/guide.md"} {
			body := serve(t, h, http.MethodGet, target, nil).Body.String()
			require.Equal(t, 1, strings.Count(body, `id="changes"`), target)
			require.Contains(t, body, `<section id="changes" hx-get="/changes"`, target)
			require.Contains(t, body, `Unrecorded on view "feature"`, target)
		}
	})

	t.Run("wrong methods get 405 with Allow", func(t *testing.T) {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			w := serve(t, h, method, "/changes", nil)
			require.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
			require.Equal(t, "GET, HEAD, POST", w.Header().Get("Allow"), method)
		}
	})
}

func TestChangesPanel(t *testing.T) {
	t.Parallel()

	t.Run("recordable entries have a box, and none is checked", func(t *testing.T) {
		body := serve(t, newSite(t, &fakeEditor{changes: sampleChanges()}), http.MethodGet, "/changes", htmx).Body.String()
		require.Contains(t, body, `Unrecorded on view "feature"`)
		require.Equal(t, map[string]bool{"docs/guide.md": false, "README.md": false}, boxes(body))
		require.Contains(t, body, `<input type="checkbox" name="path" value="docs/guide.md">`)
		e := entries(body)
		require.Equal(t, "docs/guide.md M", e["docs/guide.md"])
		require.Equal(t, "README.md M", e["README.md"])
	})

	t.Run("entries that aren't recordable show their advice and no box", func(t *testing.T) {
		body := serve(t, newSite(t, &fakeEditor{changes: sampleChanges()}), http.MethodGet, "/changes", htmx).Body.String()
		e := entries(body)
		require.Equal(t, "docs/notes.md ? move it out of the working copy, or add it to .atomicignore", e["docs/notes.md"])
		require.Equal(t, "docs/c.md C resolve the markers and record", e["docs/c.md"])
		require.Equal(t, "empty.txt M add at least one line, then record", e["empty.txt"])
		require.Equal(t, ".vault/x.md M managed by Atomic: record or restore it with the CLI", e[".vault/x.md"])
		for _, p := range []string{"docs/notes.md", "docs/c.md", "empty.txt", ".vault/x.md"} {
			require.NotContains(t, boxes(body), p)
		}
	})

	t.Run("the record form", func(t *testing.T) {
		body := serve(t, newSite(t, &fakeEditor{changes: sampleChanges()}), http.MethodGet, "/changes", htmx).Body.String()
		m := recordForm.FindStringSubmatch(body)
		require.NotNil(t, m, body)
		for _, attr := range []string{`hx-post="/changes"`, `hx-target="#changes"`, `hx-swap="outerHTML"`, `hx-disabled-elt="find button"`} {
			require.Contains(t, m[1], attr)
		}
		form := body[strings.Index(body, "<form"):strings.Index(body, "</form>")]
		require.Contains(t, form, `<input type="checkbox" name="path" value="README.md">`)
		require.Contains(t, form, `<input type="hidden" name="view" value="feature">`)
		require.Equal(t, []string{""}, messageValues(body))
		require.Contains(t, form, `<button type="submit" class="record">Record</button>`)
		require.NotContains(t, body, "No Atomic identity")
	})

	t.Run("the added warning", func(t *testing.T) {
		cv := sampleChanges()
		body := serve(t, newSite(t, &fakeEditor{changes: cv}), http.MethodGet, "/changes", htmx).Body.String()
		require.NotContains(t, body, "un-staged")
		cv.Entries = append(cv.Entries, editor.ChangeEntry{Path: "docs/d.md", Code: "A", Recordable: true, Advice: "record it first"})
		cv.AddedWarning = true
		body = serve(t, newSite(t, &fakeEditor{changes: cv}), http.MethodGet, "/changes", htmx).Body.String()
		require.Contains(t, body, "unselected added files will be un-staged")
	})

	t.Run("the empty panel has no form", func(t *testing.T) {
		body := serve(t, newSite(t, &fakeEditor{changes: editor.ChangesView{View: "feature", Identity: alice}}), http.MethodGet, "/changes", htmx).Body.String()
		require.Contains(t, body, `No unrecorded changes on view "feature"`)
		require.NotContains(t, body, "Unrecorded on view")
		require.NotContains(t, body, "<form")
		require.NotContains(t, body, `name="message"`)
	})

	t.Run("with no identity, the entries and the no-identity text, but no form", func(t *testing.T) {
		cv := sampleChanges()
		cv.Identity = nil
		body := serve(t, newSite(t, &fakeEditor{changes: cv}), http.MethodGet, "/changes", htmx).Body.String()
		require.Empty(t, boxes(body))
		require.NotContains(t, body, "<form")
		require.NotContains(t, body, `name="message"`)
		require.NotContains(t, body, "Record</button>")
		e := entries(body)
		require.Equal(t, "README.md M", e["README.md"])
		require.Equal(t, "docs/c.md C resolve the markers and record", e["docs/c.md"])
		require.Contains(t, text(body), noIdentityText)
		require.Equal(t, 1, strings.Count(body, `class="no-identity"`))
	})

	t.Run("the open file is checked only on its full page", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n")}
		h := newSite(t, ed)
		page := serve(t, h, http.MethodGet, "/files/docs/guide.md", nil).Body.String()
		require.Equal(t, map[string]bool{"docs/guide.md": true, "README.md": false}, boxes(page))
		require.Contains(t, page, `<input type="checkbox" name="path" value="docs/guide.md" checked>`)

		for _, target := range []string{"/", "/changes", "/tree"} {
			require.Equal(t, map[string]bool{"docs/guide.md": false, "README.md": false}, boxes(serve(t, h, http.MethodGet, target, nil).Body.String()), target)
		}
		for _, target := range []string{"/changes", "/files/docs/guide.md"} {
			for _, checked := range boxes(serve(t, h, http.MethodGet, target, htmx).Body.String()) {
				require.False(t, checked, target)
			}
		}
	})

	t.Run("an open file that isn't recordable isn't checked", func(t *testing.T) {
		f := guide(t, "")
		f.Doc.Path = mustPath(t, "empty.txt")
		h := newSite(t, &fakeEditor{changes: sampleChanges(), open: f})
		page := serve(t, h, http.MethodGet, "/files/empty.txt", nil).Body.String()
		require.NotContains(t, page, " checked>")
	})

	t.Run("html/template escapes the view and the paths", func(t *testing.T) {
		cv := editor.ChangesView{View: "<v>", Identity: alice, Entries: []editor.ChangeEntry{
			{Path: "<b>.md", Code: "M", Recordable: true},
			{Path: "<i>.md", Code: "?", Advice: "x"},
		}}
		body := serve(t, newSite(t, &fakeEditor{changes: cv}), http.MethodGet, "/changes", htmx).Body.String()
		require.NotContains(t, body, "<b>")
		require.NotContains(t, body, "<i>")
		require.NotContains(t, body, "<v>")
		require.Contains(t, body, `Unrecorded on view "&lt;v&gt;"`)
		require.Contains(t, body, `value="&lt;b&gt;.md"`)
	})
}

func TestChangesRefusal(t *testing.T) {
	t.Parallel()
	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run(reason.String()+" is the 503 into #flash", func(t *testing.T) {
			h := newSite(t, &fakeEditor{changesErr: &editor.Refusal{Reason: reason, Message: "busy with record; try again"}})
			w := serve(t, h, http.MethodGet, "/changes", htmx)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			require.Contains(t, w.Body.String(), "busy with record; try again")

			w = serve(t, h, http.MethodGet, "/", nil)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Contains(t, w.Body.String(), "busy with record; try again")
		})
	}

	t.Run("another error goes to the ErrorPage", func(t *testing.T) {
		h := newSite(t, &fakeEditor{changesErr: errors.New("disk on fire")})
		w := serve(t, h, http.MethodGet, "/changes", htmx)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.Contains(t, w.Body.String(), "this is likely an editor bug; see the server log")
		require.NotContains(t, w.Body.String(), "disk on fire")
	})
}

func TestNoIdentityTemplate(t *testing.T) {
	t.Parallel()
	names, err := fs.Glob(templates, "templates/*.html")
	require.NoError(t, err)
	var found []string
	for _, name := range names {
		b, err := templates.ReadFile(name)
		require.NoError(t, err)
		if strings.Contains(string(b), "No Atomic identity") {
			found = append(found, name)
		}
	}
	require.Equal(t, []string{"templates/no-identity.html"}, found)

	b, err := templates.ReadFile("templates/no-identity.html")
	require.NoError(t, err)
	require.Contains(t, string(b), `{{define "no-identity"`)
	require.Equal(t, noIdentityText, text(strings.TrimSuffix(strings.TrimPrefix(string(b), `{{define "no-identity" -}}`), "{{- end}}\n")))
}

func TestRecordPaths(t *testing.T) {
	t.Parallel()

	t.Run("every path, in order, without exact duplicates", func(t *testing.T) {
		ed := &fakeEditor{changes: sampleChanges(), recorded: editor.Recorded{Hash: "XH5475WV6QIVABCD", Message: "m", View: "feature", Identity: *alice}}
		w := post(t, newSite(t, ed), recordFields("fix the guide", "docs/guide.md", "README.md", "docs/guide.md"))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, []editor.RecordRequest{{
			View:    "feature",
			Message: "fix the guide",
			Paths:   []workspace.Path{mustPath(t, "docs/guide.md"), mustPath(t, "README.md")},
		}}, ed.records())
	})

	for _, bad := range []string{"../x", ".atomic/config.toml"} {
		t.Run(bad+" is a 422, and Record isn't called", func(t *testing.T) {
			ed := &fakeEditor{changes: sampleChanges()}
			w := post(t, newSite(t, ed), recordFields("fix", "README.md", bad))
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			require.Empty(t, ed.records())
			body := w.Body.String()
			prob := problemDiv.FindStringSubmatch(body)
			require.NotNil(t, prob, body)
			require.Contains(t, text(prob[1]), bad)
			require.Equal(t, []string{"fix"}, messageValues(body))
			require.True(t, boxes(body)["README.md"])
		})
	}

	t.Run("a path is escaped in the problem", func(t *testing.T) {
		ed := &fakeEditor{changes: sampleChanges()}
		w := post(t, newSite(t, ed), recordFields("fix", "../<b>"))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.NotContains(t, w.Body.String(), "<b>")
		require.Contains(t, w.Body.String(), "../&lt;b&gt;")
	})

	t.Run("no path is a 422", func(t *testing.T) {
		ed := &fakeEditor{changes: sampleChanges()}
		w := post(t, newSite(t, ed), recordFields("fix"))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Empty(t, ed.records())
		require.Contains(t, text(problemDiv.FindStringSubmatch(w.Body.String())[1]), "select at least one file to record")
		require.Equal(t, []string{"fix"}, messageValues(w.Body.String()))
	})

	t.Run("a missing view is the client's 400", func(t *testing.T) {
		ed := &fakeEditor{changes: sampleChanges()}
		w := post(t, newSite(t, ed), []field{{"message", "fix"}, {"path", "README.md"}})
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Empty(t, ed.records())
	})
}

// messageValues is the value of every message box in body, unescaped.
func messageValues(body string) []string {
	var out []string
	for _, m := range messageBox.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func TestRecordMessage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		fields  []field
		kept    string
		problem string
	}{
		{"missing", []field{{"view", "feature"}, {"path", "README.md"}}, "", "enter a message"},
		{"blank", recordFields("   ", "README.md"), "   ", "enter a message"},
		{"1001 runes", recordFields(strings.Repeat("é", 1001), "README.md"), strings.Repeat("é", 1001), "at most 1000 characters"},
		{"a NUL", recordFields("fix\x00it", "README.md"), "fix\x00it", "NUL"},
	}
	for _, c := range cases {
		t.Run(c.name+" is a 422 that keeps the text", func(t *testing.T) {
			ed := &fakeEditor{changes: sampleChanges()}
			w := post(t, newSite(t, ed), c.fields)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			require.Empty(t, ed.records())
			require.Empty(t, w.Header().Get("HX-Trigger"))
			body := w.Body.String()
			require.True(t, strings.HasPrefix(body, `<section id="changes" `), body)
			kept := messageValues(body)
			require.Len(t, kept, 1)
			// html/template writes a NUL as U+FFFD.
			require.Equal(t, strings.ReplaceAll(c.kept, "\x00", "�"), kept[0])
			require.True(t, boxes(body)["README.md"])
			require.False(t, boxes(body)["docs/guide.md"])
			require.Contains(t, text(problemDiv.FindStringSubmatch(body)[1]), c.problem)
			require.Equal(t, 1, ed.changesCalls())
		})
	}

	t.Run("1000 runes are accepted", func(t *testing.T) {
		msg := strings.Repeat("é", 1000)
		ed := &fakeEditor{changes: sampleChanges(), recorded: editor.Recorded{Hash: "XH5475WV6QIVABCD", Message: msg, View: "feature", Identity: *alice}}
		w := post(t, newSite(t, ed), recordFields(msg, "README.md"))
		require.Equal(t, http.StatusOK, w.Code)
		require.Len(t, ed.records(), 1)
		require.Equal(t, msg, ed.records()[0].Message)
	})
}

func TestRecordRefusals(t *testing.T) {
	t.Parallel()
	blockers := []editor.Blocker{
		{Path: "empty.txt", Code: "M", Advice: "add at least one line, then record"},
		{Path: "docs/<c>.md", Code: "C", Advice: "resolve the markers and record"},
	}
	for _, reason := range []editor.Reason{editor.NothingSelected, editor.EmptyFile, editor.ConflictMarkers, editor.NotRecordable, editor.NothingToRecord} {
		t.Run(reason.String()+" is a 422 with its Message and entries", func(t *testing.T) {
			ref := &editor.Refusal{Reason: reason, Message: "refused: " + reason.String(), Entries: blockers}
			ed := &fakeEditor{changes: sampleChanges(), recordErr: ref}
			w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			require.Empty(t, w.Header().Get("HX-Retarget"))
			require.Empty(t, w.Header().Get("HX-Trigger"))
			body := w.Body.String()
			require.True(t, strings.HasPrefix(body, `<section id="changes" `), body)
			prob := text(problemDiv.FindStringSubmatch(body)[1])
			require.Contains(t, prob, "refused: "+reason.String())
			require.Contains(t, prob, "empty.txt M add at least one line, then record")
			require.Contains(t, prob, "docs/<c>.md C resolve the markers and record")
			require.NotContains(t, body, "<c>")
			require.Equal(t, []string{"fix it"}, messageValues(body))
			require.True(t, boxes(body)["README.md"])
			require.NotContains(t, body, "No Atomic identity")
		})
	}

	t.Run("NoIdentity is a 422 with the no-identity text", func(t *testing.T) {
		ref := &editor.Refusal{Reason: editor.NoIdentity, Message: "the identity bob doesn't exist on this machine"}
		ed := &fakeEditor{changes: sampleChanges(), recordErr: ref}
		w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		body := w.Body.String()
		require.Contains(t, text(problemDiv.FindStringSubmatch(body)[1]), noIdentityText)
		require.NotContains(t, body, "bob")
		require.Equal(t, []string{"fix it"}, messageValues(body))

		// With no identity in the fresh panel either, the text shows once.
		cv := sampleChanges()
		cv.Identity = nil
		ed = &fakeEditor{changes: cv, recordErr: ref}
		body = post(t, newSite(t, ed), recordFields("fix it", "README.md")).Body.String()
		require.Equal(t, 1, strings.Count(body, `class="no-identity"`))
	})

	t.Run("ViewChanged is a 409 with its Message", func(t *testing.T) {
		msg := "the current view changed outside the editor (now main); reload"
		now := sampleChanges()
		now.View = "main"
		ed := &fakeEditor{changes: now, recordErr: &editor.Refusal{Reason: editor.ViewChanged, Message: msg}}
		w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
		require.Equal(t, http.StatusConflict, w.Code)
		require.Empty(t, w.Header().Get("HX-Retarget"))
		body := w.Body.String()
		require.True(t, strings.HasPrefix(body, `<section id="changes" `), body)
		require.Contains(t, text(problemDiv.FindStringSubmatch(body)[1]), msg)
		require.Equal(t, []string{"fix it"}, messageValues(body))
		// The panel shows the view it is on now, but the form keeps the one
		// it was submitted on, so a second Record is refused again rather
		// than recording onto main unseen.
		require.Contains(t, body, `Unrecorded on view "main"`)
		require.Contains(t, body, `<input type="hidden" name="view" value="feature">`)
		require.NotContains(t, body, `name="view" value="main"`)
	})

	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run(reason.String()+" is the 503 into #flash", func(t *testing.T) {
			ed := &fakeEditor{changes: sampleChanges(), recordErr: &editor.Refusal{Reason: reason, Message: "busy with push; try again"}}
			w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			require.Contains(t, w.Body.String(), "busy with push; try again")
		})
	}

	t.Run("another error goes to the ErrorPage", func(t *testing.T) {
		for _, err := range []error{errors.New("disk on fire"), &editor.Refusal{Reason: editor.Dirty, Message: "secret"}} {
			ed := &fakeEditor{changes: sampleChanges(), recordErr: err}
			w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
			require.Equal(t, http.StatusInternalServerError, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Contains(t, w.Body.String(), "this is likely an editor bug; see the server log")
			require.NotContains(t, w.Body.String(), "disk on fire")
			require.NotContains(t, w.Body.String(), "secret")
		}
	})

	t.Run("a refusal's re-render that can't read the panel is Changes' error", func(t *testing.T) {
		ed := &fakeEditor{changesErr: &editor.Refusal{Reason: editor.Busy, Message: "busy"}, recordErr: &editor.Refusal{Reason: editor.NothingToRecord}}
		w := post(t, newSite(t, ed), recordFields("fix it", "README.md"))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
	})
}

func TestRecordSuccess(t *testing.T) {
	t.Parallel()
	recorded := func(message string, paths ...string) editor.Recorded {
		r := editor.Recorded{Hash: "XH5475WV6QIVNMFTAHZKXTPZBK3BCCRWXGFGPZ6BAW3O6RRUCXFQC", Message: message, View: "feature", Identity: *alice}
		for _, p := range paths {
			r.Paths = append(r.Paths, mustPath(t, p))
		}
		return r
	}
	after := editor.ChangesView{View: "feature", Identity: alice, Entries: []editor.ChangeEntry{
		{Path: "docs/c.md", Code: "C", Advice: "resolve the markers and record"},
	}}

	t.Run("two files", func(t *testing.T) {
		ed := &fakeEditor{changes: after, recorded: recorded("fix the guide", "docs/guide.md", "README.md")}
		w := post(t, newSite(t, ed), recordFields("fix the guide", "docs/guide.md", "README.md"))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, []string{"tree-changed, file-changed, views-changed"}, w.Header().Values("HX-Trigger"))
		require.Empty(t, w.Header().Get("HX-Retarget"))
		body := w.Body.String()
		require.True(t, strings.HasPrefix(body, `<section id="changes" `), body)
		require.Contains(t, body, "docs/c.md")
		require.NotContains(t, body, `<div class="problem"`)
		require.Equal(t, 1, ed.changesCalls())
		flash := flashDiv.FindStringSubmatch(body)
		require.NotNil(t, flash, body)
		require.Equal(t, "Recorded XH5475WV6QIV “fix the guide” on view feature (2 files) as alice", text(flash[1]))
	})

	t.Run("one file", func(t *testing.T) {
		ed := &fakeEditor{changes: after, recorded: recorded("fix", "README.md")}
		w := post(t, newSite(t, ed), recordFields("fix", "README.md"))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "Recorded XH5475WV6QIV “fix” on view feature (1 file) as alice", text(flashDiv.FindStringSubmatch(w.Body.String())[1]))
	})

	t.Run("the fresh panel is empty and checks nothing", func(t *testing.T) {
		ed := &fakeEditor{changes: editor.ChangesView{View: "feature", Identity: alice}, recorded: recorded("fix", "README.md")}
		body := post(t, newSite(t, ed), recordFields("fix", "README.md")).Body.String()
		require.Contains(t, body, `No unrecorded changes on view "feature"`)
		require.NotContains(t, body, " checked")
	})

	t.Run("a panel that can't be read still confirms the record", func(t *testing.T) {
		for _, err := range []error{&editor.Refusal{Reason: editor.Busy, Message: "busy with push; try again"}, errors.New("disk on fire")} {
			ed := &fakeEditor{changesErr: err, recorded: recorded("fix", "README.md")}
			w := post(t, newSite(t, ed), recordFields("fix", "README.md"))
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, "none", w.Header().Get("HX-Reswap"))
			require.Equal(t, []string{"tree-changed, file-changed, views-changed, changes-changed"}, w.Header().Values("HX-Trigger"))
			body := w.Body.String()
			require.NotContains(t, body, `id="changes"`)
			require.Equal(t, "Recorded XH5475WV6QIV “fix” on view feature (1 file) as alice", text(flashDiv.FindStringSubmatch(body)[1]))
			require.Len(t, ed.records(), 1)
		}
	})

	t.Run("html/template escapes the message, the view and the identity", func(t *testing.T) {
		r := recorded("<b>x</b>", "README.md")
		r.View = "<v>"
		r.Identity.Name = "<alice>"
		ed := &fakeEditor{changes: after, recorded: r}
		w := post(t, newSite(t, ed), recordFields("<b>x</b>", "README.md"))
		require.Equal(t, http.StatusOK, w.Code)
		flash := flashDiv.FindStringSubmatch(w.Body.String())[1]
		require.Contains(t, flash, "&lt;b&gt;x&lt;/b&gt;")
		require.Contains(t, flash, "&lt;v&gt;")
		require.Contains(t, flash, "&lt;alice&gt;")
		require.NotContains(t, w.Body.String(), "<b>")
	})
}

// TestRecordErrorsHoldNoUserText checks §8.2 for POST /changes: hypermedia
// logs err.Error(), so changes.go builds no error of its own with
// fmt.Errorf or errors.New, where a message or a path could end up.
func TestRecordErrorsHoldNoUserText(t *testing.T) {
	t.Parallel()
	src, err := sources.ReadFile("changes.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "changes.go", src, parser.SkipObjectResolution)
	require.NoError(t, err)
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok {
			name := id.Name + "." + sel.Sel.Name
			require.NotContains(t, []string{"fmt.Errorf", "errors.New", "fmt.Sprintf"}, name, "changes.go uses %s at %s", name, fset.Position(sel.Pos()))
		}
		return true
	})
}

func TestOpenPath(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, body string) {
		t.Helper()
		m := openPath.FindAllStringSubmatch(body, -1)
		require.Len(t, m, 1, body)
		require.Equal(t, "docs/a b#1.md", html.UnescapeString(m[0][1]))
		form := body[strings.Index(body, "<form"):strings.Index(body, "</form>")]
		require.NotContains(t, form, "open-path")
		require.NotContains(t, form, `name="open"`)
	}
	f := guide(t, "x\n")
	f.Doc.Path = mustPath(t, "docs/a b#1.md")

	t.Run("in editor", func(t *testing.T) {
		h := newSite(t, &fakeEditor{open: f})
		check(t, serve(t, h, http.MethodGet, "/files/docs/a%20b%231.md", htmx).Body.String())
	})

	t.Run("in editor-stale", func(t *testing.T) {
		cur := f
		cur.Doc.Base = otherBase
		h := newSite(t, &fakeEditor{saveErr: &editor.Refusal{Reason: editor.Stale, Current: &cur}})
		w := put(t, h, "/files/docs/a%20b%231.md", saveFields("mine\n"))
		require.Equal(t, http.StatusConflict, w.Code)
		require.Contains(t, w.Body.String(), "editor-stale")
		check(t, w.Body.String())
	})
}
