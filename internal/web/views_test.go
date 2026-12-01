package web_test

import (
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// sampleOverview is the viewbar of design §5.2: the current view feature,
// a draft of dev, among views in each push state.
func sampleOverview() editor.Overview {
	return editor.Overview{
		Current: "feature",
		Views: []editor.ViewInfo{
			{Name: "dev", Scope: "shared", Push: editor.PushStatePushed},
			{Name: "feature", Scope: "draft", Parent: "dev", Current: true, Push: editor.PushStateUnpushed, Unpushed: 2},
			{Name: "one", Scope: "draft", Parent: "feature", Push: editor.PushStateUnpushed, Unpushed: 1},
			{Name: "solo", Scope: "draft", Parent: "dev", Push: editor.PushStateLocalOnly},
			{Name: "old", Scope: "shared", Push: editor.PushStateUnknown},
		},
		Authors: []repo.Author{alice},
	}
}

// The push-state texts of design §5.3, one for each PushState.
const (
	unknownText = "push state unknown (not cloned or pushed in this run)"
	twoText     = "2 changes recorded since the last clone or push in this run"
	oneText     = "1 change recorded since the last clone or push in this run"
)

var (
	viewbarRoot   = regexp.MustCompile(`<div id="viewbar" ([^>]*)>`)
	viewOptionTag = regexp.MustCompile(`<option value="([^"]*)"( selected)?>([^<]*)</option>`)
	switchForm    = regexp.MustCompile(`<form class="switch-form" ([^>]*)>`)
	newViewButton = regexp.MustCompile(`<button type="button" class="new-view" ([^>]*)>New view…</button>`)
	filterButton  = regexp.MustCompile(`<button type="button" class="view-filter" ([^>]*)>([^<]*)</button>`)
	pushStateSpan = regexp.MustCompile(`<span class="push-state">([^<]*)</span>`)
	identityLine  = regexp.MustCompile(`<p class="identity">([^<]*)</p>`)
	viewNewForm   = regexp.MustCompile(`<form class="view-new" ([^>]*)>`)
	nameInput     = regexp.MustCompile(`<input type="text" name="name" maxlength="100" value="([^"]*)">`)
	switchBox     = regexp.MustCompile(`<input type="checkbox" name="switch"( checked)?>`)
	headerBlock   = regexp.MustCompile(`(?s)<header id="header">(.*?)</header>`)
	bannerBlock   = regexp.MustCompile(`(?s)<div id="banner">(.*?)</div>\s*<div id="flash"`)
	pageFlash     = regexp.MustCompile(`(?s)<div id="flash" aria-live="polite">(.*?)</div>\s*<main`)
	dialogBlock   = regexp.MustCompile(`(?s)<div id="dialog">(.*?)</div>\s*</body>`)
	oobFlash      = regexp.MustCompile(`(?s)<div id="flash" hx-swap-oob="true" aria-live="polite">(.*?)</div>\s*<div id="dialog"`)
	oobDialog     = regexp.MustCompile(`<div id="dialog" hx-swap-oob="true"></div>`)
	blockerItem   = regexp.MustCompile(`(?s)<ul class="blockers">(.*?)</ul>`)
)

// sendForm sends method target with fields, urlencoded, as htmx sends the
// view forms.
func sendForm(t *testing.T, h http.Handler, method, target string, fields []field) *httptest.ResponseRecorder {
	t.Helper()
	v := url.Values{}
	for _, f := range fields {
		v.Add(f.name, f.value)
	}
	body := v.Encode()
	r := newRequest(t, method, target, nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ContentLength = int64(len(body))
	r.Body = io.NopCloser(strings.NewReader(body))
	return send(t, h, r)
}

// viewOptions maps each option of the viewbar's select to its label, and says
// which one is selected.
func viewOptions(body string) (labels map[string]string, order []string, selected string) {
	labels = make(map[string]string)
	for _, m := range viewOptionTag.FindAllStringSubmatch(body, -1) {
		name := html.UnescapeString(m[1])
		labels[name] = text(m[3])
		order = append(order, name)
		if m[2] != "" {
			selected = name
		}
	}
	return labels, order, selected
}

// requireFlash checks that w is retargeted into #flash with status.
func requireFlash(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
	require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
	require.Contains(t, w.Header().Values("Vary"), "HX-Request")
	require.Empty(t, w.Header().Get("HX-Redirect"))
	require.False(t, isFullPage(w.Body.String()))
}

// dirtyBlockers are the entries of a Dirty refusal, one of each kind.
func dirtyBlockers() []editor.Blocker {
	return []editor.Blocker{
		{Path: "docs/guide.md", Code: "M", Advice: "record it first"},
		{Path: "notes <1>.md", Code: "?", Advice: "move it out of the working copy, or add it to .atomicignore"},
		{Path: ".vault/x.md", Code: "M", Advice: "managed by Atomic: record or restore it with the CLI"},
	}
}

// requireBlockers checks that body lists every one of dirtyBlockers, with
// its code and advice.
func requireBlockers(t *testing.T, body string) {
	t.Helper()
	m := blockerItem.FindStringSubmatch(body)
	require.NotNil(t, m, body)
	items := entryItem.FindAllStringSubmatch(m[1], -1)
	require.Len(t, items, len(dirtyBlockers()))
	for i, b := range dirtyBlockers() {
		require.Equal(t, b.Path+" "+b.Code+" "+b.Advice, text(items[i][1]))
	}
}

func TestViewsRoute(t *testing.T) {
	t.Parallel()

	t.Run("the viewbar fragment for htmx", func(t *testing.T) {
		ed := &fakeEditor{overview: sampleOverview()}
		w := serve(t, newSite(t, ed), http.MethodGet, "/views", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.True(t, strings.HasPrefix(body, `<div id="viewbar" `), body)
		attrs := viewbarRoot.FindStringSubmatch(body)[1]
		require.Contains(t, attrs, `hx-get="/views"`)
		require.Contains(t, attrs, `hx-trigger="views-changed from:body"`)
		require.Contains(t, attrs, `hx-swap="outerHTML"`)
		require.Equal(t, []bool{false}, ed.overviewCalls())

		form := switchForm.FindStringSubmatch(body)
		require.NotNil(t, form)
		require.Contains(t, form[1], `hx-put="/views/current"`)
		require.Contains(t, form[1], `hx-swap="none"`)
		require.Contains(t, form[1], `hx-include="#open-path"`)
		require.Contains(t, body, `<select name="to">`)
		require.Contains(t, body, `<input type="hidden" name="from" value="feature">`)
		require.Contains(t, body, `<button type="submit" class="switch">Switch</button>`)

		nb := newViewButton.FindStringSubmatch(body)
		require.NotNil(t, nb)
		require.Contains(t, nb[1], `hx-get="/views/new"`)
		require.Contains(t, nb[1], `hx-target="#dialog"`)
		require.Contains(t, nb[1], `hx-swap="innerHTML"`)

		require.Equal(t, "push: "+twoText, text(pushStateSpan.FindStringSubmatch(body)[0]))

		filter := filterButton.FindStringSubmatch(body)
		require.NotNil(t, filter)
		require.Equal(t, "Show all views", filter[2])
		require.Contains(t, filter[1], `hx-get="/views?all=true"`)
		require.Contains(t, filter[1], `hx-target="#viewbar"`)
		require.Contains(t, filter[1], `hx-swap="outerHTML"`)
	})

	t.Run("all=true reaches Overview and is kept", func(t *testing.T) {
		ed := &fakeEditor{overview: sampleOverview()}
		w := serve(t, newSite(t, ed), http.MethodGet, "/views?all=true", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.Equal(t, []bool{true}, ed.overviewCalls())
		require.Contains(t, viewbarRoot.FindStringSubmatch(body)[1], `hx-get="/views?all=true"`)
		filter := filterButton.FindStringSubmatch(body)
		require.NotNil(t, filter)
		require.Equal(t, "Show fewer views", filter[2])
		require.Contains(t, filter[1], `hx-get="/views"`)
		require.Contains(t, filter[1], `hx-target="#viewbar"`)
		require.Contains(t, filter[1], `hx-swap="outerHTML"`)
	})

	t.Run("the full page otherwise", func(t *testing.T) {
		restore := map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}
		for _, headers := range []map[string]string{nil, restore} {
			ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overview: sampleOverview()}
			w := serve(t, newSite(t, ed), http.MethodGet, "/views?all=true", headers)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Header().Values("Vary"), "HX-Request")
			body := w.Body.String()
			require.True(t, isFullPage(body))
			require.Equal(t, 1, strings.Count(body, `id="viewbar"`))
			require.Equal(t, []bool{true}, ed.overviewCalls())
		}
	})

	t.Run("a malformed all is a 400", func(t *testing.T) {
		ed := &fakeEditor{overview: sampleOverview()}
		for _, target := range []string{"/views?all=x", "/views?all=true&all=false"} {
			w := serve(t, newSite(t, ed), http.MethodGet, target, htmx)
			require.Equal(t, http.StatusBadRequest, w.Code, target)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
		}
		require.Empty(t, ed.overviewCalls())
	})

	t.Run("Busy is a 503 into #flash", func(t *testing.T) {
		ed := &fakeEditor{overviewErr: &editor.Refusal{Reason: editor.Busy, Message: "busy with push; try again"}}
		w := serve(t, newSite(t, ed), http.MethodGet, "/views", htmx)
		requireFlash(t, w, http.StatusServiceUnavailable)
		require.Contains(t, w.Body.String(), "busy with push; try again")
	})
}

func TestViewbarContents(t *testing.T) {
	t.Parallel()

	t.Run("the option labels and the push-state texts", func(t *testing.T) {
		body := serve(t, newSite(t, &fakeEditor{overview: sampleOverview()}), http.MethodGet, "/views", htmx).Body.String()
		labels, order, selected := viewOptions(body)
		require.Equal(t, []string{"dev", "feature", "one", "solo", "old"}, order)
		require.Equal(t, "feature", selected)
		require.Equal(t, map[string]string{
			"dev":     "dev (shared) · pushed",
			"feature": "feature (draft ← dev) · " + twoText,
			"one":     "one (draft ← feature) · " + oneText,
			"solo":    "solo (draft ← dev) · not pushed yet",
			"old":     "old (shared) · " + unknownText,
		}, labels)
	})

	t.Run("each option's value is the exact view name", func(t *testing.T) {
		o := editor.Overview{Current: `a"b&c`, Views: []editor.ViewInfo{{Name: `a"b&c`, Push: editor.PushStateUnknown}}}
		body := serve(t, newSite(t, &fakeEditor{overview: o}), http.MethodGet, "/views", htmx).Body.String()
		_, order, selected := viewOptions(body)
		require.Equal(t, []string{`a"b&c`}, order)
		require.Equal(t, `a"b&c`, selected)
	})

	t.Run("the current view's push state, for each state", func(t *testing.T) {
		cases := map[string]editor.ViewInfo{
			"pushed":         {Push: editor.PushStatePushed},
			"not pushed yet": {Push: editor.PushStateLocalOnly},
			unknownText:      {Push: editor.PushStateUnknown},
			oneText:          {Push: editor.PushStateUnpushed, Unpushed: 1},
			twoText:          {Push: editor.PushStateUnpushed, Unpushed: 2},
		}
		for want, info := range cases {
			info.Name = "feature"
			o := editor.Overview{Current: "feature", Views: []editor.ViewInfo{info}}
			body := serve(t, newSite(t, &fakeEditor{overview: o}), http.MethodGet, "/views", htmx).Body.String()
			require.Equal(t, "push: "+want, text(pushStateSpan.FindStringSubmatch(body)[0]))
		}
	})

	t.Run("the identity line", func(t *testing.T) {
		line := func(o editor.Overview) string {
			body := serve(t, newSite(t, &fakeEditor{overview: o}), http.MethodGet, "/views", htmx).Body.String()
			m := identityLine.FindStringSubmatch(body)
			require.NotNil(t, m, body)
			return html.UnescapeString(m[1])
		}

		require.Equal(t, "signed by alice <alice@example.com>", line(sampleOverview()), "the last author")

		o := sampleOverview()
		o.Authors = nil
		require.Equal(t, "signed by the sidecar's identity", line(o), "before the first record")

		o.Authors = []repo.Author{{Name: "alice"}}
		require.Equal(t, "signed by alice", line(o), "no email, no brackets")

		o.Authors = []repo.Author{alice, {Name: "bob", Email: "bob@example.com"}}
		require.Equal(t, "signed by alice <alice@example.com>, bob <bob@example.com>", line(o), "two authors joined")

		o.Authors = []repo.Author{{Name: "<b>", Email: "<i>"}}
		body := serve(t, newSite(t, &fakeEditor{overview: o}), http.MethodGet, "/views", htmx).Body.String()
		require.NotContains(t, body, "<b>")
		require.NotContains(t, body, "<i>")
	})

	t.Run("one template gives the push-state text", func(t *testing.T) {
		names, err := templates.ReadDir("templates")
		require.NoError(t, err)
		var found []string
		for _, e := range names {
			b, err := templates.ReadFile("templates/" + e.Name())
			require.NoError(t, err)
			if strings.Contains(string(b), "recorded since the last clone or push in this run") {
				found = append(found, e.Name())
			}
			require.LessOrEqual(t, strings.Count(string(b), "recorded since the last clone or push in this run"), 1, e.Name())
		}
		require.Equal(t, []string{"views.html"}, found)
	})
}

func TestPageViewbar(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"/", "/files/docs/guide.md"} {
		t.Run(target+" has the viewbar in its header", func(t *testing.T) {
			ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n"), overview: sampleOverview()}
			body := serve(t, newSite(t, ed), http.MethodGet, target, nil).Body.String()
			require.True(t, isFullPage(body))
			require.Equal(t, 1, strings.Count(body, `id="viewbar"`))
			require.Contains(t, headerBlock.FindStringSubmatch(body)[1], `<div id="viewbar" `)
			require.Equal(t, []bool{false}, ed.overviewCalls())
			require.NotContains(t, bannerBlock.FindStringSubmatch(body)[1], "stale file index")
		})

		t.Run(target+" shows the needs-reindex banner", func(t *testing.T) {
			o := sampleOverview()
			o.NeedsReindex = true
			ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n"), overview: o}
			body := serve(t, newSite(t, ed), http.MethodGet, target, nil).Body.String()
			banner := text(bannerBlock.FindStringSubmatch(body)[1])
			require.Contains(t, banner, `Atomic reports a stale file index, so some files may show as modified. Run "atomic status --reindex" in /home/u/work to rebuild it.`)
		})

		t.Run(target+" has no identity banner before the first record", func(t *testing.T) {
			o := sampleOverview()
			o.Authors = nil
			ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n"), overview: o}
			body := serve(t, newSite(t, ed), http.MethodGet, target, nil).Body.String()
			banner := text(bannerBlock.FindStringSubmatch(body)[1])
			require.NotContains(t, banner, "identity")
			require.NotContains(t, body, "No Atomic identity")
		})
	}

	t.Run("an Overview failure fails the page", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overviewErr: &editor.Refusal{Reason: editor.Locked, Message: "another atomic command is using this working copy"}}
		w := serve(t, newSite(t, ed), http.MethodGet, "/", nil)
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Contains(t, w.Body.String(), "another atomic command is using this working copy")
	})
}

func TestSwitchView(t *testing.T) {
	t.Parallel()

	switchFields := func(from, to, open string) []field {
		fields := []field{{"from", from}, {"to", to}}
		if open != "" {
			fields = append(fields, field{"open", open})
		}
		return fields
	}

	t.Run("the redirects", func(t *testing.T) {
		cases := []struct {
			name   string
			open   string
			exists bool
			want   string
			path   string
		}{
			{"the open file still exists", "docs/a b.md", true, "/files/docs/a%20b.md?switched=dev", "docs/a b.md"},
			{"the open file is gone", "docs/a b.md", false, "/?switched=dev&closed=docs%2Fa+b.md", "docs/a b.md"},
			{"no file was open", "", false, "/?switched=dev", ""},
			{"no file was open, whatever OpenExists says", "", true, "/?switched=dev", ""},
			{"an invalid open is absent", "../x", true, "/?switched=dev", ""},
			{"a hidden open is absent", ".atomic/config.toml", true, "/?switched=dev", ""},
		}
		for _, c := range cases {
			ed := &fakeEditor{switched: editor.Switched{From: "dev", To: "feature", OpenExists: c.exists}}
			w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("dev", "feature", c.open))
			require.Equal(t, http.StatusOK, w.Code, c.name)
			require.Equal(t, c.want, w.Header().Get("HX-Redirect"), c.name)
			require.Empty(t, w.Body.String(), c.name)
			require.Empty(t, w.Header().Get("HX-Retarget"), c.name)
			calls := ed.switches()
			require.Len(t, calls, 1, c.name)
			require.Equal(t, "dev", calls[0].From, c.name)
			require.Equal(t, "feature", calls[0].To, c.name)
			require.Equal(t, c.path, calls[0].Open.String(), c.name)
		}
	})

	t.Run("the open file reaches SwitchView", func(t *testing.T) {
		ed := &fakeEditor{switched: editor.Switched{OpenExists: true}}
		sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("dev", "feature", "docs/guide.md"))
		require.Equal(t, []editor.SwitchRequest{{From: "dev", To: "feature", Open: mustPath(t, "docs/guide.md")}}, ed.switches())
	})

	t.Run("from equal to to is a no-op that still calls SwitchView", func(t *testing.T) {
		ed := &fakeEditor{switched: editor.Switched{From: "feature", To: "feature", NoOp: true}}
		w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "feature", "docs/guide.md"))
		requireFlash(t, w, http.StatusOK)
		require.Equal(t, "already on view feature", text(w.Body.String()))
		require.Len(t, ed.switches(), 1)
	})

	t.Run("Dirty is a 409 listing every blocker", func(t *testing.T) {
		ed := &fakeEditor{switchErr: &editor.Refusal{Reason: editor.Dirty, Message: "the working copy has unrecorded changes", Entries: dirtyBlockers()}}
		w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "dev", ""))
		requireFlash(t, w, http.StatusConflict)
		body := w.Body.String()
		require.True(t, strings.HasPrefix(text(body), "Can't switch to dev: the working copy has unrecorded changes."), text(body))
		requireBlockers(t, body)
		require.NotContains(t, strings.ToLower(text(body)), "force")
		require.NotContains(t, strings.ToLower(text(body)), "stash")
	})

	t.Run("ViewChanged is a 409 with its message", func(t *testing.T) {
		msg := "the current view changed outside the editor (now other); reload"
		ed := &fakeEditor{switchErr: &editor.Refusal{Reason: editor.ViewChanged, Message: msg}}
		w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "dev", ""))
		requireFlash(t, w, http.StatusConflict)
		require.Equal(t, msg, text(w.Body.String()))
	})

	t.Run("ViewNotFound is a 422 with its message", func(t *testing.T) {
		ed := &fakeEditor{switchErr: &editor.Refusal{Reason: editor.ViewNotFound, Message: "there is no view named nosuch"}}
		w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "nosuch", ""))
		requireFlash(t, w, http.StatusUnprocessableEntity)
		require.Equal(t, "there is no view named nosuch", text(w.Body.String()))
	})

	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run(reason.String()+" is a 503", func(t *testing.T) {
			ed := &fakeEditor{switchErr: &editor.Refusal{Reason: reason, Message: "busy with record; try again"}}
			w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "dev", ""))
			requireFlash(t, w, http.StatusServiceUnavailable)
			require.Contains(t, w.Body.String(), "busy with record; try again")
		})
	}

	t.Run("a SwitchFailed is a 500", func(t *testing.T) {
		atomicErr := &repo.Error{Kind: repo.Internal, Message: "view switch failed <bad>", Stages: []string{"loading view"}, Hint: "run atomic status"}
		cases := []struct {
			name   string
			err    error
			want   string
			atomic bool
		}{
			{"with Current", &editor.SwitchFailed{Current: "feature", Err: errors.New("exit 128")}, "The switch to dev failed; the current view is feature.", false},
			{"without Current", &editor.SwitchFailed{Err: errors.New("exit 128")}, "The switch to dev failed; reload to see the current view.", false},
			{"with a repo.Error", &editor.SwitchFailed{Current: "feature", Err: atomicErr}, "The switch to dev failed; the current view is feature.", true},
			{"wrapped", errors.Join(errors.New("context"), &editor.SwitchFailed{Current: "feature", Err: atomicErr}), "The switch to dev failed; the current view is feature.", true},
		}
		for _, c := range cases {
			ed := &fakeEditor{switchErr: c.err}
			w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "dev", ""))
			requireFlash(t, w, http.StatusInternalServerError)
			body := w.Body.String()
			require.True(t, strings.HasPrefix(text(body), c.want), c.name+": "+text(body))
			if c.atomic {
				require.Contains(t, body, `<div class="atomic-error">`, c.name)
				require.Contains(t, body, "view switch failed &lt;bad&gt;", c.name)
				require.Contains(t, text(body), "loading view", c.name)
				require.Contains(t, text(body), "Hint: run atomic status", c.name)
			} else {
				require.NotContains(t, body, "atomic-error", c.name)
				require.Equal(t, c.want, text(body), c.name)
			}
			require.NotContains(t, body, "exit 128", c.name)
		}
	})

	t.Run("any other error goes to the ErrorPage", func(t *testing.T) {
		for _, err := range []error{errors.New("disk on fire"), &editor.Refusal{Reason: editor.Auth, Message: "secret"}} {
			ed := &fakeEditor{switchErr: err}
			w := sendForm(t, newSite(t, ed), http.MethodPut, "/views/current", switchFields("feature", "dev", ""))
			require.Equal(t, http.StatusInternalServerError, w.Code)
			require.Equal(t, "#flash", w.Header().Get("HX-Retarget"))
			require.Contains(t, w.Body.String(), "this is likely an editor bug; see the server log")
			require.NotContains(t, w.Body.String(), "disk on fire")
			require.NotContains(t, w.Body.String(), "secret")
		}
	})

	t.Run("a missing from or to is a 400, and SwitchView isn't called", func(t *testing.T) {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		for _, fields := range [][]field{
			{{"to", "dev"}},
			{{"from", "feature"}},
			{{"from", ""}, {"to", "dev"}},
			{{"from", "feature"}, {"to", "dev"}, {"to", "one"}},
		} {
			w := sendForm(t, h, http.MethodPut, "/views/current", fields)
			require.Equal(t, http.StatusBadRequest, w.Code)
		}
		require.Empty(t, ed.switches())
	})
}

func TestNewViewForm(t *testing.T) {
	t.Parallel()

	requireForm := func(t *testing.T, body string) {
		t.Helper()
		form := viewNewForm.FindStringSubmatch(body)
		require.NotNil(t, form, body)
		require.Contains(t, form[1], `hx-post="/views"`)
		require.Contains(t, form[1], `hx-target="#viewbar"`)
		require.Contains(t, form[1], `hx-swap="outerHTML"`)
		require.Contains(t, form[1], `hx-include="#open-path"`)
		require.Equal(t, "", nameInput.FindStringSubmatch(body)[1])
		require.Equal(t, " checked", switchBox.FindStringSubmatch(body)[1])
		require.Contains(t, body, `<input type="hidden" name="from" value="feature">`)
		require.Contains(t, text(body), "Creates a draft view seeded with every change in feature.")
		require.Contains(t, body, `<button type="submit" class="create">Create</button>`)
		require.Contains(t, body, `<button type="button" class="close" data-dialog-close>Close</button>`)
	}

	t.Run("the fragment for htmx", func(t *testing.T) {
		ed := &fakeEditor{overview: sampleOverview()}
		w := serve(t, newSite(t, ed), http.MethodGet, "/views/new", htmx)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.False(t, isFullPage(body))
		require.True(t, strings.HasPrefix(body, `<form class="view-new" `), body)
		requireForm(t, body)
	})

	t.Run("the full page with the form in #dialog otherwise", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overview: sampleOverview()}
		w := serve(t, newSite(t, ed), http.MethodGet, "/views/new", nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		require.True(t, isFullPage(body))
		dialog := dialogBlock.FindStringSubmatch(body)
		require.NotNil(t, dialog)
		requireForm(t, dialog[1])
		require.Equal(t, 1, strings.Count(body, `<form class="view-new"`))
	})

	t.Run("the home page's dialog is empty", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overview: sampleOverview()}
		body := serve(t, newSite(t, ed), http.MethodGet, "/", nil).Body.String()
		require.Contains(t, body, `<div id="dialog"></div>`)
	})
}

func TestCreateView(t *testing.T) {
	t.Parallel()

	createFields := func(name string, switchTo bool, open string) []field {
		fields := []field{{"name", name}, {"from", "feature"}}
		if switchTo {
			fields = append(fields, field{"switch", "on"})
		}
		if open != "" {
			fields = append(fields, field{"open", open})
		}
		return fields
	}

	requireDialog := func(t *testing.T, w *httptest.ResponseRecorder, name string, switched bool, problem string) {
		t.Helper()
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		require.Equal(t, "#dialog", w.Header().Get("HX-Retarget"))
		require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.True(t, strings.HasPrefix(body, `<form class="view-new" `), body)
		require.Equal(t, name, html.UnescapeString(nameInput.FindStringSubmatch(body)[1]))
		require.Equal(t, switched, switchBox.FindStringSubmatch(body)[1] != "")
		require.Contains(t, text(problemDiv.FindStringSubmatch(body)[1]), problem)
		require.Contains(t, body, `<input type="hidden" name="from" value="feature">`)
	}

	t.Run("a name ValidNewViewName refuses is a 422, without CreateView", func(t *testing.T) {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		rule := `a view name is 1 to 100 of A-Z, a-z, 0-9, '.', '_' and '-', starts with a letter or digit, doesn't end with '.', and doesn't contain ".."`
		for _, name := range []string{"a\tb", "é", "-lead", "a..b", "trail."} {
			w := sendForm(t, h, http.MethodPost, "/views", createFields(name, true, ""))
			requireDialog(t, w, name, true, rule)
			require.NotContains(t, html.UnescapeString(problemDiv.FindStringSubmatch(w.Body.String())[1]), "repo:")
		}
		w := sendForm(t, h, http.MethodPost, "/views", createFields("-lead", false, ""))
		requireDialog(t, w, "-lead", false, "starts with a letter or digit")
		w = sendForm(t, h, http.MethodPost, "/views", createFields(strings.Repeat("a", 101), false, ""))
		requireDialog(t, w, strings.Repeat("a", 101), false, "at most 100 characters")
		w = sendForm(t, h, http.MethodPost, "/views", createFields("", false, ""))
		requireDialog(t, w, "", false, "enter a name for the view")
		require.Empty(t, ed.creates())
	})

	for _, c := range []struct {
		reason editor.Reason
		msg    string
	}{
		{editor.ViewExists, "a view named draft already exists"},
		{editor.InvalidViewName, "the name isn't one the editor creates"},
	} {
		t.Run(c.reason.String()+" is a 422 into #dialog", func(t *testing.T) {
			ed := &fakeEditor{createErr: &editor.Refusal{Reason: c.reason, Message: c.msg}}
			w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", true, ""))
			requireDialog(t, w, "draft", true, c.msg)
			require.Equal(t, []editor.CreateViewRequest{{From: "feature", Name: "draft", Switch: true}}, ed.creates())
		})
	}

	t.Run("ViewChanged is a 409 into #flash", func(t *testing.T) {
		msg := "the current view changed outside the editor (now other); reload"
		ed := &fakeEditor{createErr: &editor.Refusal{Reason: editor.ViewChanged, Message: msg}}
		w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", false, ""))
		requireFlash(t, w, http.StatusConflict)
		require.Equal(t, msg, text(w.Body.String()))
	})

	for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
		t.Run(reason.String()+" is a 503 into #flash", func(t *testing.T) {
			ed := &fakeEditor{createErr: &editor.Refusal{Reason: reason, Message: "busy with push; try again"}}
			w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", false, ""))
			requireFlash(t, w, http.StatusServiceUnavailable)
			require.Contains(t, w.Body.String(), "busy with push; try again")
		})
	}

	t.Run("any other error goes to the ErrorPage", func(t *testing.T) {
		ed := &fakeEditor{createErr: errors.New("disk on fire")}
		w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", false, ""))
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Contains(t, w.Body.String(), "this is likely an editor bug; see the server log")
		require.NotContains(t, w.Body.String(), "disk on fire")
	})

	// requireCreated checks a 200 with the viewbar, an out-of-band flash
	// and an empty out-of-band dialog, and returns the flash's text.
	requireCreated := func(t *testing.T, w *httptest.ResponseRecorder) (flash string) {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Empty(t, w.Header().Get("HX-Redirect"))
		require.Empty(t, w.Header().Get("HX-Retarget"))
		body := w.Body.String()
		require.True(t, strings.HasPrefix(body, `<div id="viewbar" `), body)
		require.Equal(t, 1, strings.Count(body, `id="viewbar"`))
		m := oobFlash.FindStringSubmatch(body)
		require.NotNil(t, m, body)
		require.Len(t, oobDialog.FindAllString(body, -1), 1)
		return m[1]
	}

	t.Run("created without switching", func(t *testing.T) {
		cases := []struct {
			name    string
			created editor.CreatedView
			want    string
		}{
			{"seeded with k changes", editor.CreatedView{Name: "draft", From: "feature", Seeded: 3, SeededKnown: true}, "Created draft view draft from feature (seeded with 3 changes)"},
			{"seeded with 1 change", editor.CreatedView{Name: "draft", From: "feature", Seeded: 1, SeededKnown: true}, "Created draft view draft from feature (seeded with 1 change)"},
			{"seeded unknown", editor.CreatedView{Name: "draft", From: "feature"}, "Created draft view draft from feature"},
		}
		for _, c := range cases {
			ed := &fakeEditor{overview: sampleOverview(), created: c.created}
			w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", false, "docs/guide.md"))
			flash := requireCreated(t, w)
			require.Equal(t, c.want, text(flash), c.name)
			require.Contains(t, flash, `class="flash flash-ok"`, c.name)
			require.Equal(t, []editor.CreateViewRequest{{From: "feature", Name: "draft"}}, ed.creates(), c.name)
			require.Equal(t, []bool{false}, ed.overviewCalls(), c.name)
		}
	})

	t.Run("created and switched is the redirect", func(t *testing.T) {
		cases := []struct{ open, want string }{
			{"docs/a b.md", "/files/docs/a%20b.md?switched=feature"},
			{"", "/?switched=feature"},
			{"../x", "/?switched=feature"},
		}
		for _, c := range cases {
			ed := &fakeEditor{created: editor.CreatedView{Name: "draft", From: "feature", Switched: true}}
			w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", true, c.open))
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, c.want, w.Header().Get("HX-Redirect"), c.open)
			require.Empty(t, w.Body.String())
			require.Equal(t, []editor.CreateViewRequest{{From: "feature", Name: "draft", Switch: true}}, ed.creates())
			require.Empty(t, ed.overviewCalls())
		}
	})

	t.Run("created but not switched", func(t *testing.T) {
		prefix := "Created view draft; not switched: "
		atomicErr := &repo.Error{Kind: repo.Internal, Message: "view switch failed", Hint: "run atomic status"}
		cases := []struct {
			name     string
			err      error
			want     string
			blockers bool
			atomic   bool
		}{
			{"Dirty", &editor.Refusal{Reason: editor.Dirty, Message: "the working copy has unrecorded changes", Entries: dirtyBlockers()}, prefix + "the working copy has unrecorded changes:", true, false},
			{"Locked", &editor.Refusal{Reason: editor.Locked, Message: "another atomic command is using this working copy"}, prefix + "another atomic command is using this working copy", false, false},
			{"SwitchFailed", &editor.SwitchFailed{Current: "feature", Err: atomicErr}, prefix + "the current view is feature", false, true},
			{"SwitchFailed without Current", &editor.SwitchFailed{Err: errors.New("exit 128")}, prefix + "reload to see the current view", false, false},
		}
		for _, c := range cases {
			ed := &fakeEditor{overview: sampleOverview(), created: editor.CreatedView{Name: "draft", From: "feature", NotSwitched: c.err}}
			w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", true, ""))
			flash := requireCreated(t, w)
			require.True(t, strings.HasPrefix(text(flash), c.want), c.name+": "+text(flash))
			if c.blockers {
				requireBlockers(t, flash)
			} else {
				require.NotContains(t, flash, "blockers", c.name)
			}
			if c.atomic {
				require.Contains(t, flash, `<div class="atomic-error">`, c.name)
				require.Contains(t, text(flash), "Hint: run atomic status", c.name)
			} else {
				require.NotContains(t, flash, "atomic-error", c.name)
			}
			if !c.blockers && !c.atomic {
				require.Equal(t, c.want, text(flash), c.name)
			}
		}
	})

	t.Run("a fresh Overview that fails still says the view was created", func(t *testing.T) {
		ed := &fakeEditor{overviewErr: errors.New("status failed"), created: editor.CreatedView{Name: "draft", From: "feature"}}
		w := sendForm(t, newSite(t, ed), http.MethodPost, "/views", createFields("draft", false, ""))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "none", w.Header().Get("HX-Reswap"))
		require.Empty(t, w.Header().Get("HX-Trigger"))
		body := w.Body.String()
		require.NotContains(t, body, `id="viewbar"`)
		require.Equal(t, "Created draft view draft from feature the viewbar couldn't be refreshed; reload to see the new view", text(oobFlash.FindStringSubmatch(body)[1]))
		require.Len(t, oobDialog.FindAllString(body, -1), 1)
	})

	t.Run("a missing from or a repeated switch is a 422 into #dialog", func(t *testing.T) {
		ed := &fakeEditor{}
		h := newSite(t, ed)
		w := sendForm(t, h, http.MethodPost, "/views", []field{{"name", "draft"}, {"switch", "on"}})
		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		require.Equal(t, "#dialog", w.Header().Get("HX-Retarget"))
		require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
		body := w.Body.String()
		require.Equal(t, "draft", nameInput.FindStringSubmatch(body)[1])
		require.Equal(t, " checked", switchBox.FindStringSubmatch(body)[1])
		require.Contains(t, text(problemDiv.FindStringSubmatch(body)[1]), "the form doesn't say which view it was opened on")

		w = sendForm(t, h, http.MethodPost, "/views", []field{{"name", "draft"}, {"from", "feature"}, {"switch", "on"}, {"switch", "on"}})
		requireDialog(t, w, "draft", false, "the form sent the switch box more than once")
		require.Empty(t, ed.creates())
	})
}

func TestSwitchNotices(t *testing.T) {
	t.Parallel()

	pageWith := func(t *testing.T, target string) (flash, body string) {
		t.Helper()
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), open: guide(t, "# Guide\n"), overview: sampleOverview()}
		w := serve(t, newSite(t, ed), http.MethodGet, target, nil)
		require.Equal(t, http.StatusOK, w.Code, target)
		body = w.Body.String()
		m := pageFlash.FindStringSubmatch(body)
		require.NotNil(t, m, target)
		return m[1], body
	}

	for _, base := range []string{"/", "/files/docs/guide.md"} {
		t.Run(base+" renders no notice for values it can't vouch for", func(t *testing.T) {
			for _, q := range []string{
				"",
				"?switched=%3Cscript%3E",
				"?switched=nosuch",
				"?switched=Dev",
				"?closed=.atomic/config.toml",
				"?closed=..%2Fx",
				"?closed=../x",
				"?switched=dev&switched=one",
			} {
				flash, body := pageWith(t, base+q)
				require.Empty(t, flash, base+q)
				require.NotContains(t, body, "<script>", base+q)
				require.NotContains(t, body, "Switched from", base+q)
				require.NotContains(t, body, "isn't in view", base+q)
			}
		})

		t.Run(base+" renders both notices, escaped", func(t *testing.T) {
			flash, _ := pageWith(t, base+"?switched=dev&closed=docs/a.md")
			require.Equal(t, `<p class="flash flash-ok" role="status">Switched from dev to feature</p><p class="flash flash-note" role="status">docs/a.md isn&#39;t in view feature</p>`, flash)

			flash, _ = pageWith(t, base+"?switched=dev&closed=docs%2F%3Cb%3E.md")
			require.Contains(t, flash, "docs/&lt;b&gt;.md isn&#39;t in view feature")
			require.NotContains(t, flash, "<b>")
		})
	}

	t.Run("a switched view name is escaped", func(t *testing.T) {
		o := sampleOverview()
		o.Views = append(o.Views, editor.ViewInfo{Name: "<i>x</i>", Push: editor.PushStateUnknown})
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overview: o}
		body := serve(t, newSite(t, ed), http.MethodGet, "/?switched="+url.QueryEscape("<i>x</i>"), nil).Body.String()
		flash := pageFlash.FindStringSubmatch(body)[1]
		require.Contains(t, flash, "Switched from &lt;i&gt;x&lt;/i&gt; to feature")
		require.NotContains(t, flash, "<i>")
	})
}

func TestViewRoutesMethods(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})
	for _, c := range []struct{ method, target, allow string }{
		{http.MethodDelete, "/views", "GET, HEAD, POST"},
		{http.MethodPut, "/views", "GET, HEAD, POST"},
		{http.MethodPost, "/views/current", "PUT"},
		{http.MethodGet, "/views/current", "PUT"},
		{http.MethodPost, "/views/new", "GET, HEAD"},
	} {
		w := serve(t, h, c.method, c.target, nil)
		require.Equal(t, http.StatusMethodNotAllowed, w.Code, c.method+" "+c.target)
		require.Equal(t, c.allow, w.Header().Get("Allow"), c.method+" "+c.target)
	}
}
