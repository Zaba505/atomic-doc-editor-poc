package web_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The bases of the documents the tests open and save.
var (
	diskBase  = strings.Repeat("a", 64)
	newBase   = strings.Repeat("b", 64)
	otherBase = strings.Repeat("c", 64)
)

// guide is docs/guide.md as Open returns it: an editable, unrecorded LF file.
func guide(t *testing.T, text string) editor.OpenFile {
	t.Helper()
	return editor.OpenFile{
		Doc:      workspace.Document{Path: mustPath(t, "docs/guide.md"), Text: text, EOL: workspace.LF, Base: diskBase, Size: int64(len(text))},
		State:    editor.FileUnrecorded,
		Code:     "M",
		Editable: true,
		View:     "feature",
	}
}

// field is one field of a multipart form, in the order it is sent.
type field struct{ name, value string }

// saveFields is the editor's form as the page sends it.
func saveFields(content string) []field {
	return []field{{"content", content}, {"base", diskBase}, {"view", "feature"}}
}

// put sends PUT target with fields as a multipart form, as htmx sends the
// editor's form.
func put(t *testing.T, h http.Handler, target string, fields []field) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, f := range fields {
		require.NoError(t, mw.WriteField(f.name, f.value))
	}
	require.NoError(t, mw.Close())
	r := newRequest(t, http.MethodPut, target, nil)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.ContentLength = int64(body.Len())
	r.Body = io.NopCloser(&body)
	return send(t, h, r)
}

var (
	editorRoot   = regexp.MustCompile(`<div class="(editor(?: editor-stale)?)" data-buffer="([a-z]+)">`)
	fileState    = regexp.MustCompile(`<span id="file-state" ([^>]*)>(.*?)</span>\s*(?:<span class="eol"|</div>)`)
	editorForm   = regexp.MustCompile(`<form class="editor-form" ([^>]*)>`)
	textarea     = regexp.MustCompile(`(?s)<textarea name="content"([^>]*)>\n(.*?)</textarea>`)
	hiddenInput  = regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)">`)
	saveButton   = regexp.MustCompile(`<button type="submit" class="save"[^>]*>Save <kbd>Ctrl\+S</kbd></button>`)
	reloadButton = regexp.MustCompile(`<button type="button" class="reload" ([^>]*)>Reload</button>`)
	unsavedSpan  = regexp.MustCompile(`<span class="unsaved"( hidden)?>`)
	bannerPara   = regexp.MustCompile(`<p class="banner" role="note">([^<]*)</p>`)
)

// rendered is an editor fragment taken apart.
type rendered struct {
	class, buffer string
	stateAttrs    string
	state         string
	formAttrs     string
	textareaAttrs string
	text          string
	hidden        map[string]string
	save          bool
	reloadAttrs   string
	unsavedHidden bool
	banners       []string
}

// parseEditor takes apart the one editor fragment in body.
func parseEditor(t *testing.T, body string) rendered {
	t.Helper()
	var r rendered
	roots := editorRoot.FindAllStringSubmatch(body, -1)
	require.Len(t, roots, 1, body)
	r.class, r.buffer = roots[0][1], roots[0][2]
	if m := fileState.FindStringSubmatch(body); m != nil {
		r.stateAttrs, r.state = m[1], m[2]
	}
	if m := editorForm.FindStringSubmatch(body); m != nil {
		r.formAttrs = m[1]
	}
	if m := textarea.FindStringSubmatch(body); m != nil {
		r.textareaAttrs, r.text = m[1], m[2]
	}
	r.hidden = make(map[string]string)
	for _, m := range hiddenInput.FindAllStringSubmatch(body, -1) {
		r.hidden[m[1]] = m[2]
	}
	r.save = saveButton.MatchString(body)
	if m := reloadButton.FindStringSubmatch(body); m != nil {
		r.reloadAttrs = m[1]
	}
	if m := unsavedSpan.FindStringSubmatch(body); m != nil {
		r.unsavedHidden = m[1] != ""
	}
	for _, m := range bannerPara.FindAllStringSubmatch(body, -1) {
		r.banners = append(r.banners, m[1])
	}
	return r
}

func TestOpenRenders(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{tree: sampleTree(t), open: guide(t, "# Guide\n")}
	h := newSite(t, ed)

	t.Run("the fragment for htmx", func(t *testing.T) {
		w := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		require.Empty(t, w.Header().Get("HX-Trigger"))
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.True(t, strings.HasPrefix(body, `<div class="editor" data-buffer="saved">`), body)
	})

	t.Run("the full page otherwise, with the tree and the file open", func(t *testing.T) {
		restore := map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}
		for _, headers := range []map[string]string{nil, restore} {
			w := serve(t, h, http.MethodGet, "/files/docs/guide.md", headers)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			body := w.Body.String()
			require.True(t, isFullPage(body))
			require.Contains(t, body, `<nav id="tree"`)
			require.Contains(t, body, `<section id="editor"><div class="editor" data-buffer="saved">`)
			require.NotContains(t, body, "Choose a file")
			require.Equal(t, "# Guide\n", parseEditor(t, body).text)
		}
	})

	t.Run("Open is called with the parsed path", func(t *testing.T) {
		ed := &fakeEditor{open: guide(t, "")}
		serve(t, newSite(t, ed), http.MethodGet, "/files/docs/a%20b%231.md", htmx)
		require.Equal(t, []workspace.Path{mustPath(t, "docs/a b#1.md")}, ed.openCalls())
	})
}

func TestEditorFragment(t *testing.T) {
	t.Parallel()
	f := guide(t, "# Guide\n")
	h := newSite(t, &fakeEditor{open: f})
	body := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx).Body.String()
	r := parseEditor(t, body)

	t.Run("the header", func(t *testing.T) {
		require.Contains(t, body, `<span class="path">docs/guide.md</span>`)
		require.Contains(t, r.stateAttrs, `hx-get="/files/docs/guide.md"`)
		require.Contains(t, r.stateAttrs, `hx-trigger="file-changed from:body"`)
		require.Contains(t, r.stateAttrs, `hx-select="#file-state"`)
		require.Contains(t, r.stateAttrs, `hx-swap="outerHTML"`)
		require.Equal(t, `<span class="code">M</span> <span class="state">unrecorded</span>`, r.state)
		require.Contains(t, body, `<span class="eol" title="line endings">LF</span>`)
		require.Contains(t, body, `<span class="bom" title="encoding">UTF-8</span>`)
	})

	t.Run("the form", func(t *testing.T) {
		for _, attr := range []string{`hx-put="/files/docs/guide.md"`, `hx-encoding="multipart/form-data"`, `hx-target="#editor"`, `hx-swap="innerHTML"`, `hx-disabled-elt="find button"`} {
			require.Contains(t, r.formAttrs, attr)
		}
		require.Equal(t, "# Guide\n", r.text)
		require.NotContains(t, r.textareaAttrs, "readonly")
		require.Equal(t, map[string]string{"base": diskBase, "view": "feature"}, r.hidden)
		require.True(t, r.save)
		for _, attr := range []string{`hx-get="/files/docs/guide.md"`, `hx-target="#editor"`, `hx-swap="innerHTML"`} {
			require.Contains(t, r.reloadAttrs, attr)
		}
		require.True(t, r.unsavedHidden)
		require.Contains(t, body, "unsaved changes")
		require.Empty(t, r.banners)
	})

	t.Run("the Save button comes first, so find button disables it", func(t *testing.T) {
		require.Less(t, strings.Index(body, `class="save"`), strings.Index(body, `class="reload"`))
	})

	t.Run("the path is escaped", func(t *testing.T) {
		f := guide(t, "x\n")
		h := newSite(t, &fakeEditor{open: f})
		body := serve(t, h, http.MethodGet, "/files/docs/%3Cb%3E&amp.md", htmx).Body.String()
		require.Contains(t, body, `<span class="path">docs/&lt;b&gt;&amp;amp.md</span>`)
		require.NotContains(t, body, "<b>")
	})

	t.Run("a leading blank line survives", func(t *testing.T) {
		h := newSite(t, &fakeEditor{open: guide(t, "\nhello\n")})
		body := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx).Body.String()
		require.Regexp(t, `<textarea name="content"[^>]*>`+"\n\nhello\n</textarea>", body)
	})

	t.Run("the text is escaped inside the textarea", func(t *testing.T) {
		h := newSite(t, &fakeEditor{open: guide(t, "</textarea><script>alert(1)</script>")})
		body := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx).Body.String()
		require.Contains(t, body, ">\n&lt;/textarea&gt;&lt;script&gt;alert(1)&lt;/script&gt;</textarea>")
		require.NotContains(t, body, "<script>")
		require.Equal(t, 1, strings.Count(body, "</textarea>"))
	})
}

func TestEditorStates(t *testing.T) {
	t.Parallel()

	open := func(t *testing.T, f editor.OpenFile) (string, rendered) {
		t.Helper()
		w := serve(t, newSite(t, &fakeEditor{open: f}), http.MethodGet, "/files/docs/guide.md", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		return body, parseEditor(t, body)
	}

	t.Run("conflicted: editable, with its help", func(t *testing.T) {
		f := guide(t, ">>>>>>> 1\na\n======= 1 [ABC]\nb\n<<<<<<< 1\n")
		f.State, f.Code = editor.FileConflicted, "C"
		f.Banners = []string{"conflicted: lines between >>>>>>> N and <<<<<<< N are the alternatives; ======= N [HASH] separates them"}
		_, r := open(t, f)
		require.Equal(t, []string{"conflicted: lines between &gt;&gt;&gt;&gt;&gt;&gt;&gt; N and &lt;&lt;&lt;&lt;&lt;&lt;&lt; N are the alternatives; ======= N [HASH] separates them"}, r.banners)
		require.Equal(t, `<span class="code">C</span> <span class="state">conflicted</span>`, r.state)
		require.NotContains(t, r.textareaAttrs, "readonly")
		require.True(t, r.save)
	})

	readOnly := map[string]func(*editor.OpenFile){
		"mixed line endings": func(f *editor.OpenFile) {
			f.Doc.ReadOnly = "mixed line endings"
			f.Banners = []string{"read-only: mixed line endings"}
		},
		"untracked": func(f *editor.OpenFile) {
			f.State, f.Code = editor.FileUntracked, "?"
			f.Banners = []string{"not tracked: read-only"}
		},
		"other": func(f *editor.OpenFile) {
			f.State, f.Code = editor.FileOther, "U"
			f.Banners = []string{"atomic reports this file as pending_untrack: use the CLI"}
		},
	}
	for name, change := range readOnly {
		t.Run(name+": readonly, with no Save button", func(t *testing.T) {
			f := guide(t, "text <kept>\n")
			f.Editable = false
			change(&f)
			body, r := open(t, f)
			require.Contains(t, r.textareaAttrs, " readonly")
			require.Equal(t, "text &lt;kept&gt;\n", r.text)
			require.False(t, r.save)
			require.NotContains(t, body, `class="save"`)
			require.NotEmpty(t, r.reloadAttrs)
			require.Len(t, r.banners, 1)
			require.Equal(t, f.Banners[0], r.banners[0])
		})
	}

	t.Run("an untracked file shows its state", func(t *testing.T) {
		f := guide(t, "x\n")
		f.Editable = false
		readOnly["untracked"](&f)
		_, r := open(t, f)
		require.Equal(t, `<span class="code">?</span> <span class="state">untracked</span>`, r.state)
	})

	t.Run("a recorded file has no code", func(t *testing.T) {
		f := guide(t, "x\n")
		f.State, f.Code = editor.FileRecorded, ""
		_, r := open(t, f)
		require.Equal(t, `<span class="state">recorded</span>`, r.state)
	})

	indicators := []struct {
		eol      workspace.EOL
		bom      bool
		eolLabel string
		bomLabel string
	}{
		{workspace.LF, false, "LF", "UTF-8"},
		{workspace.CRLF, false, "CRLF", "UTF-8"},
		{workspace.LF, true, "LF", "UTF-8 BOM"},
		{workspace.CRLF, true, "CRLF", "UTF-8 BOM"},
	}
	for _, c := range indicators {
		t.Run("indicators "+c.eolLabel+" "+c.bomLabel, func(t *testing.T) {
			f := guide(t, "x\n")
			f.Doc.EOL, f.Doc.BOM = c.eol, c.bom
			body, _ := open(t, f)
			require.Contains(t, body, `<span class="eol" title="line endings">`+c.eolLabel+`</span>`)
			require.Contains(t, body, `<span class="bom" title="encoding">`+c.bomLabel+`</span>`)
		})
	}

	for _, reason := range []string{"binary or not UTF-8; not editable", "too large to edit here"} {
		t.Run("a file Open doesn't show: "+reason, func(t *testing.T) {
			f := editor.OpenFile{
				Doc:     workspace.Document{Path: mustPath(t, "docs/guide.md"), ReadOnly: reason},
				State:   editor.FileRecorded,
				Banners: []string{"read-only: " + reason},
				View:    "feature",
			}
			body, r := open(t, f)
			require.Contains(t, body, `<span class="path">docs/guide.md</span>`)
			require.Contains(t, body, `<p class="unshown">`+reason+`</p>`)
			require.NotContains(t, body, "<form")
			require.NotContains(t, body, "<textarea")
			require.NotContains(t, body, `class="eol"`)
			require.Equal(t, "saved", r.buffer)
		})
	}
}

// badPaths are paths ParsePath refuses. A ".." path isn't among them,
// because http.ServeMux redirects it before any handler runs.
func badPaths() []string {
	return []string{
		"/files/.git/config",
		"/files/sub/.atomic/config.toml",
		"/files/.vault/x.md",
		"/files/-rf",
		"/files/a%00b",
		"/files/" + strings.Repeat("a", 4097),
	}
}

func TestFilePathNotFound(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{open: guide(t, "x\n"), saved: guide(t, "x\n")}
	h := newSite(t, ed)
	missing := serve(t, newSite(t, &fakeEditor{openErr: fs.ErrNotExist}), http.MethodGet, "/files/docs/guide.md", htmx).Body.String()
	for _, target := range badPaths() {
		name := target
		if len(name) > 40 {
			name = name[:40] + "..."
		}
		w := serve(t, h, http.MethodGet, target, htmx)
		require.Equal(t, http.StatusNotFound, w.Code, "GET "+name)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"), "GET "+name)
		require.Equal(t, missing, w.Body.String(), "GET "+name+" reads like a missing file")

		w = put(t, h, target, saveFields("x\n"))
		require.Equal(t, http.StatusNotFound, w.Code, "PUT "+name)
		require.Empty(t, w.Header().Get("HX-Trigger"), "PUT "+name)
	}
	require.Empty(t, ed.openCalls())
	require.Empty(t, ed.saves())
}

func TestOpenErrors(t *testing.T) {
	t.Parallel()

	t.Run("not a regular file, or missing, is the same 404", func(t *testing.T) {
		var bodies []string
		for _, err := range []error{
			fmt.Errorf("editor: read: %w", workspace.ErrNotRegular),
			fmt.Errorf("editor: read: %w", &fs.PathError{Op: "lstat", Path: "docs/guide.md", Err: fs.ErrNotExist}),
		} {
			h := newSite(t, &fakeEditor{openErr: err})
			for _, headers := range []map[string]string{htmx, nil} {
				w := serve(t, h, http.MethodGet, "/files/docs/guide.md", headers)
				require.Equal(t, http.StatusNotFound, w.Code, err.Error())
				require.NotContains(t, w.Body.String(), "guide.md")
				bodies = append(bodies, w.Body.String())
			}
		}
		require.Equal(t, bodies[0], bodies[2])
		require.Equal(t, bodies[1], bodies[3])
	})

	t.Run("a missing file under the sidecar's error isn't the 404", func(t *testing.T) {
		err := fmt.Errorf("editor: status: %w", &repo.Error{Kind: repo.Unavailable, Err: fs.ErrNotExist})
		w := serve(t, newSite(t, &fakeEditor{openErr: err}), http.MethodGet, "/files/docs/guide.md", htmx)
		require.Equal(t, http.StatusInternalServerError, w.Code)
	})

	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run(reason.String()+" is the 503 into #flash", func(t *testing.T) {
			h := newSite(t, &fakeEditor{openErr: &editor.Refusal{Reason: reason, Message: "busy with save; try again"}})
			w := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx)
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Contains(t, w.Body.String(), "busy with save; try again")
		})
	}

	t.Run("any other error goes to the ErrorPage", func(t *testing.T) {
		h := newSite(t, &fakeEditor{openErr: errors.New("disk on fire")})
		w := serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.NotContains(t, w.Body.String(), "disk on fire")
	})

	t.Run("the full page's Tree error is answered too", func(t *testing.T) {
		h := newSite(t, &fakeEditor{open: guide(t, "x\n"), err: &editor.Refusal{Reason: editor.Busy, Message: "busy"}})
		w := serve(t, h, http.MethodGet, "/files/docs/guide.md", nil)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}

func TestSave(t *testing.T) {
	t.Parallel()

	t.Run("200 writes and triggers the panels", func(t *testing.T) {
		saved := guide(t, "# Guide\nmore\n")
		saved.Doc.Base = newBase
		ed := &fakeEditor{saved: saved}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("# Guide\r\nmore\r\n"))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, []string{"tree-changed, changes-changed"}, w.Header().Values("HX-Trigger"))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		r := parseEditor(t, w.Body.String())
		require.Equal(t, "editor", r.class)
		require.Equal(t, "saved", r.buffer)
		require.Equal(t, newBase, r.hidden["base"])
		require.Equal(t, "# Guide\nmore\n", r.text)
		require.True(t, r.save)
		require.True(t, r.unsavedHidden)

		require.Equal(t, []editor.SaveRequest{{
			Path: mustPath(t, "docs/guide.md"),
			View: "feature",
			Base: diskBase,
			Text: "# Guide\r\nmore\r\n",
		}}, ed.saves())
	})

	t.Run("409 stale keeps the text and loads the disk base", func(t *testing.T) {
		cur := guide(t, "someone else's text\n")
		cur.Doc.Base = otherBase
		ed := &fakeEditor{saveErr: &editor.Refusal{Reason: editor.Stale, Message: "docs/guide.md changed on disk since you opened it", Current: &cur}}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("my text\n"))
		require.Equal(t, http.StatusConflict, w.Code)
		require.Empty(t, w.Header().Get("HX-Trigger"))
		body := w.Body.String()
		r := parseEditor(t, body)
		require.Equal(t, "editor editor-stale", r.class)
		require.Equal(t, "unsaved", r.buffer)
		require.Contains(t, body, `<p class="stale" role="alert">docs/guide.md changed on disk since you opened it.</p>`)
		require.Equal(t, "my text\n", r.text)
		require.NotContains(t, body, "someone else")
		require.Equal(t, map[string]string{"base": otherBase, "view": "feature"}, r.hidden)
		require.True(t, r.save)
		require.NotEmpty(t, r.reloadAttrs)
		require.Contains(t, r.formAttrs, `hx-put="/files/docs/guide.md"`)
		require.False(t, r.unsavedHidden)
	})

	t.Run("409 when the view changed keeps the text and the view", func(t *testing.T) {
		msg := "the current view changed outside the editor (now main); reload"
		ed := &fakeEditor{saveErr: &editor.Refusal{Reason: editor.ViewChanged, Message: msg}}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("my text\n"))
		require.Equal(t, http.StatusConflict, w.Code)
		require.Empty(t, w.Header().Get("HX-Trigger"))
		r := parseEditor(t, w.Body.String())
		require.Equal(t, "editor", r.class)
		require.Equal(t, "unsaved", r.buffer)
		require.Equal(t, []string{msg}, r.banners)
		require.Equal(t, "my text\n", r.text)
		require.Equal(t, map[string]string{"base": diskBase, "view": "feature"}, r.hidden)
		require.NotEmpty(t, r.reloadAttrs)
		require.False(t, r.save)
		require.Contains(t, r.textareaAttrs, " readonly")
	})

	t.Run("409 stale onto a file no longer editable keeps the text readonly", func(t *testing.T) {
		cur := guide(t, "")
		cur.Doc = workspace.Document{Path: mustPath(t, "docs/guide.md"), ReadOnly: "binary or not UTF-8; not editable"}
		cur.Editable = false
		ed := &fakeEditor{saveErr: &editor.Refusal{Reason: editor.Stale, Current: &cur}}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("my text\n"))
		require.Equal(t, http.StatusConflict, w.Code)
		r := parseEditor(t, w.Body.String())
		require.Equal(t, "editor editor-stale", r.class)
		require.Equal(t, "my text\n", r.text)
		require.Contains(t, r.textareaAttrs, " readonly")
		require.False(t, r.save)
		require.NotEmpty(t, r.reloadAttrs)
	})

	t.Run("422 too large keeps the text, and Save isn't called", func(t *testing.T) {
		ed := &fakeEditor{saved: guide(t, "")}
		o := options(ed)
		o.MaxFileBytes = 10
		h, err := web.New(setup(), o)
		require.NoError(t, err)
		w := put(t, h, "/files/docs/guide.md", saveFields("0123456789X"))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Empty(t, w.Header().Get("HX-Trigger"))
		r := parseEditor(t, w.Body.String())
		require.Equal(t, "unsaved", r.buffer)
		require.Equal(t, "0123456789X", r.text)
		require.Len(t, r.banners, 1)
		require.Contains(t, r.banners[0], "too large")
		require.True(t, r.save)
		require.NotContains(t, r.textareaAttrs, "readonly")
		require.Empty(t, ed.saves())
	})

	t.Run("422 not editable shows the refusal's Message", func(t *testing.T) {
		ed := &fakeEditor{saveErr: &editor.Refusal{Reason: editor.NotEditable, Message: "untracked: not editable here"}}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("my text\n"))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Empty(t, w.Header().Get("HX-Trigger"))
		r := parseEditor(t, w.Body.String())
		require.Equal(t, "unsaved", r.buffer)
		require.Equal(t, []string{"untracked: not editable here"}, r.banners)
		require.Equal(t, "my text\n", r.text)
		require.False(t, r.save)
		require.Contains(t, r.textareaAttrs, " readonly")
	})

	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run("503 "+reason.String()+" is retargeted into #flash", func(t *testing.T) {
			ed := &fakeEditor{saveErr: &editor.Refusal{Reason: reason, Message: "busy with record; try again"}}
			w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields("my text\n"))
			require.Equal(t, http.StatusServiceUnavailable, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Empty(t, w.Header().Get("HX-Trigger"))
			require.Contains(t, w.Body.String(), "busy with record; try again")
		})
	}

	t.Run("404 when the file isn't regular or is gone", func(t *testing.T) {
		for _, err := range []error{
			fmt.Errorf("editor: write: %w", workspace.ErrNotRegular),
			fmt.Errorf("editor: write: %w", fs.ErrNotExist),
		} {
			w := put(t, newSite(t, &fakeEditor{saveErr: err}), "/files/docs/guide.md", saveFields("x\n"))
			require.Equal(t, http.StatusNotFound, w.Code, err.Error())
			require.Empty(t, w.Header().Get("HX-Trigger"))
		}
	})

	t.Run("anything else goes to the ErrorPage", func(t *testing.T) {
		for _, err := range []error{
			errors.New("disk on fire"),
			&editor.Refusal{Reason: editor.Dirty, Message: "secret"},
			&editor.Refusal{Reason: editor.Stale, Message: "no current file"},
		} {
			w := put(t, newSite(t, &fakeEditor{saveErr: err}), "/files/docs/guide.md", saveFields("x\n"))
			require.Equal(t, http.StatusInternalServerError, w.Code, err.Error())
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Empty(t, w.Header().Get("HX-Trigger"))
			require.NotContains(t, w.Body.String(), "secret")
		}
	})
}

func TestSaveForm(t *testing.T) {
	t.Parallel()

	bad := map[string][]field{
		"a missing base":     {{"content", "x"}, {"view", "feature"}},
		"an upper-case base": {{"content", "x"}, {"base", strings.ToUpper(diskBase)}, {"view", "feature"}},
		"a short base":       {{"content", "x"}, {"base", diskBase[1:]}, {"view", "feature"}},
		"a missing view":     {{"content", "x"}, {"base", diskBase}},
		"an empty view":      {{"content", "x"}, {"base", diskBase}, {"view", ""}},
	}
	for name, fields := range bad {
		t.Run(name+" is a 400", func(t *testing.T) {
			ed := &fakeEditor{saved: guide(t, "x")}
			w := put(t, newSite(t, ed), "/files/docs/guide.md", fields)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Empty(t, w.Header().Get("HX-Trigger"))
			require.Empty(t, ed.saves())
		})
	}

	t.Run("ReadForm's own errors go to the ErrorPage", func(t *testing.T) {
		ed := &fakeEditor{saved: guide(t, "x")}
		r := newRequest(t, http.MethodPut, "/files/docs/guide.md", nil)
		r.Header.Set("Content-Type", "text/plain")
		r.Body = io.NopCloser(strings.NewReader("content=x"))
		w := send(t, newSite(t, ed), r)
		require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
		require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		require.Empty(t, ed.saves())
	})

	contents := map[string]string{
		"empty content reaches Save as empty": "",
		"CRLF reaches Save unchanged":         "a\r\nb\r\n",
	}
	for name, content := range contents {
		t.Run(name, func(t *testing.T) {
			ed := &fakeEditor{saved: guide(t, "")}
			w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields(content))
			require.Equal(t, http.StatusOK, w.Code)
			saves := ed.saves()
			require.Len(t, saves, 1)
			require.Equal(t, content, saves[0].Text)
		})
	}

	t.Run("content over MaxFileBytes only because of CRLF is accepted", func(t *testing.T) {
		const maxFileBytes = 1 << 20
		content := strings.Repeat("a\r\n", maxFileBytes/2)
		require.Greater(t, len(content), maxFileBytes)
		require.Len(t, workspace.NormalizeNewlines(content), maxFileBytes)
		ed := &fakeEditor{saved: guide(t, "")}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields(content))
		require.Equal(t, http.StatusOK, w.Code)
		saves := ed.saves()
		require.Len(t, saves, 1)
		require.Equal(t, content, saves[0].Text)
	})

	t.Run("one byte over MaxFileBytes after normalising is refused", func(t *testing.T) {
		const maxFileBytes = 1 << 20
		content := strings.Repeat("a\r\n", maxFileBytes/2) + "a"
		ed := &fakeEditor{saved: guide(t, "")}
		w := put(t, newSite(t, ed), "/files/docs/guide.md", saveFields(content))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Empty(t, ed.saves())
	})
}

func TestDataBuffer(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{open: guide(t, "x\n"), saved: guide(t, "x\n")}
	h := newSite(t, ed)
	require.Equal(t, "saved", parseEditor(t, serve(t, h, http.MethodGet, "/files/docs/guide.md", htmx).Body.String()).buffer)
	require.Equal(t, "saved", parseEditor(t, put(t, h, "/files/docs/guide.md", saveFields("x\n")).Body.String()).buffer)

	cur := guide(t, "y\n")
	for _, err := range []error{
		&editor.Refusal{Reason: editor.Stale, Current: &cur},
		&editor.Refusal{Reason: editor.ViewChanged, Message: "view changed"},
		&editor.Refusal{Reason: editor.NotEditable, Message: "not editable"},
	} {
		w := put(t, newSite(t, &fakeEditor{saveErr: err}), "/files/docs/guide.md", saveFields("x\n"))
		require.Equal(t, "unsaved", parseEditor(t, w.Body.String()).buffer, err.Error())
	}
}

func TestFileRoutesMethods(t *testing.T) {
	t.Parallel()
	w := serve(t, newSite(t, &fakeEditor{}), http.MethodPost, "/files/docs/guide.md", nil)
	require.Equal(t, http.StatusMethodNotAllowed, w.Code)
	require.Equal(t, "GET, HEAD, PUT", w.Header().Get("Allow"))
}
