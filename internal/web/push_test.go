package web_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

// sampleOrigin is the remote named origin of every plan the tests build.
func sampleOrigin(t *testing.T) *repo.Remote {
	t.Helper()
	u, err := repo.ParseRemoteURL("https://tenant.atomic.storage/workspaces/ws/projects/p/code")
	require.NoError(t, err)
	return &repo.Remote{Name: "origin", URL: u, Default: true}
}

// samplePlan is design §5.4's example: feature, a draft of dev, which is a
// shared view of main, in three push states.
func samplePlan(t *testing.T) editor.PushPlan {
	t.Helper()
	return editor.PushPlan{
		View: "feature",
		Chain: []editor.ViewInfo{
			{Name: "main", Scope: "shared", Push: editor.PushStatePushed},
			{Name: "dev", Scope: "shared", Parent: "main", Push: editor.PushStateUnpushed, Unpushed: 2},
			{Name: "feature", Scope: "draft", Parent: "dev", Current: true, Push: editor.PushStateLocalOnly},
		},
		Unrecorded: 2,
		Authors:    []repo.Author{alice},
		Origin:     sampleOrigin(t),
		CanPush:    true,
	}
}

var (
	pushButton    = regexp.MustCompile(`<button type="button" class="push" ([^>]*)>Push…</button>`)
	pushForm      = regexp.MustCompile(`<form class="push-confirm" ([^>]*)>`)
	confirmButton = regexp.MustCompile(`<button type="submit" class="confirm"( disabled)?>Confirm</button>`)
	chainLine     = regexp.MustCompile(`<p class="chain">(.*?)</p>`)
	pushIndicator = regexp.MustCompile(`<p id="push-indicator" class="htmx-indicator" role="status">Pushing…</p>`)
	pushResultDiv = regexp.MustCompile(`(?s)<div class="push-result">(.*)</div>`)
	atomicDiv     = regexp.MustCompile(`(?s)<div class="atomic-error">(.*?)</div>`)
)

const (
	pushedOnlyText  = "Pushed view feature to origin as alice."
	noOriginSayText = "This working copy has no remote named origin; the editor pushes only to origin."
)

// confirm fetches GET /push as htmx does and returns its body, after
// checking that it is the push-confirm fragment.
func confirm(t *testing.T, plan editor.PushPlan) string {
	t.Helper()
	w := serve(t, newSite(t, &fakeEditor{plan: plan}), http.MethodGet, "/push", htmx)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Header().Values("Vary"), "HX-Request")
	body := w.Body.String()
	require.False(t, isFullPage(body))
	require.True(t, strings.HasPrefix(body, `<form class="push-confirm" `), body)
	return body
}

// postPush sends POST /push with fields, as htmx sends the confirm form.
func postPush(t *testing.T, ed *fakeEditor, fields ...field) *httptest.ResponseRecorder {
	t.Helper()
	return sendForm(t, newSite(t, ed), http.MethodPost, "/push", fields)
}

// requireDialog checks that w is a push-result with status, retargeted into
// #dialog, with no HX-Trigger, and returns its text.
func requireDialog(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	require.Equal(t, "#dialog", w.Header().Get("HX-Retarget"))
	require.Equal(t, "innerHTML", w.Header().Get("HX-Reswap"))
	require.Contains(t, w.Header().Values("Vary"), "HX-Request")
	if status != http.StatusOK {
		require.Empty(t, w.Header().Get("HX-Trigger"))
	}
	body := w.Body.String()
	require.False(t, isFullPage(body))
	m := pushResultDiv.FindStringSubmatch(body)
	require.NotNil(t, m, body)
	require.Contains(t, body, `<button type="button" class="close" data-dialog-close>Close</button>`)
	return text(m[1])
}

func TestPushButton(t *testing.T) {
	t.Parallel()
	body := serve(t, newSite(t, &fakeEditor{overview: sampleOverview()}), http.MethodGet, "/views", htmx).Body.String()
	m := pushButton.FindStringSubmatch(body)
	require.NotNil(t, m, body)
	require.Contains(t, m[1], `hx-get="/push"`)
	require.Contains(t, m[1], `hx-target="#dialog"`)
	require.Contains(t, m[1], `hx-swap="innerHTML"`)
}

func TestPushConfirm(t *testing.T) {
	t.Parallel()

	t.Run("the form and its sentences", func(t *testing.T) {
		body := confirm(t, samplePlan(t))
		form := pushForm.FindStringSubmatch(body)
		require.NotNil(t, form, body)
		for _, attr := range []string{`hx-post="/push"`, `hx-target="#dialog"`, `hx-swap="innerHTML"`, `hx-disabled-elt="find button"`, `hx-indicator="#push-indicator"`} {
			require.Contains(t, form[1], attr)
		}
		require.Regexp(t, pushIndicator, body)
		require.Contains(t, body, `<input type="hidden" name="view" value="feature">`)
		button := confirmButton.FindStringSubmatch(body)
		require.NotNil(t, button, body)
		require.Empty(t, button[1])
		require.Contains(t, body, `<button type="button" class="close" data-dialog-close>Close</button>`)

		got := text(body)
		require.Contains(t, got, "Push view feature to origin (https://tenant.atomic.storage/workspaces/ws/projects/p/code) as alice.")
		require.Contains(t, got, "feature arrives as a draft view.")
		require.Contains(t, got, "Not included: unsaved edits in the editor.")
		require.Contains(t, got, "2 files have unrecorded edits; only recorded changes are pushed.")
		require.NotContains(t, got, noOriginSayText)
	})

	t.Run("the chain, root first, with mixed push states", func(t *testing.T) {
		body := confirm(t, samplePlan(t))
		m := chainLine.FindStringSubmatch(body)
		require.NotNil(t, m, body)
		require.Equal(t, "Atomic pushes the whole chain, root first: main (shared, pushed) → dev (shared, "+twoText+") → feature (draft, not pushed yet)", text(m[1]))
	})

	t.Run("a one-view chain with an unknown push state", func(t *testing.T) {
		plan := samplePlan(t)
		plan.Chain = []editor.ViewInfo{{Name: "feature", Scope: "shared", Current: true, Push: editor.PushStateUnknown}}
		body := confirm(t, plan)
		m := chainLine.FindStringSubmatch(body)
		require.NotNil(t, m, body)
		require.Equal(t, "Atomic pushes the whole chain, root first: feature (shared, "+unknownText+")", text(m[1]))
	})

	t.Run("the draft sentence only for a draft view", func(t *testing.T) {
		plan := samplePlan(t)
		plan.Chain[2].Scope = "shared"
		require.NotContains(t, text(confirm(t, plan)), "arrives as a draft view")

		plan = samplePlan(t)
		plan.Chain[1].Scope = "draft" // a draft parent doesn't make the current view a draft
		plan.Chain[2].Scope = "shared"
		require.NotContains(t, text(confirm(t, plan)), "arrives as a draft view")
	})

	t.Run("the unrecorded sentence for 0, 1 and 2 entries", func(t *testing.T) {
		cases := map[int]string{
			0: "",
			1: "1 file has unrecorded edits; only recorded changes are pushed.",
			2: "2 files have unrecorded edits; only recorded changes are pushed.",
		}
		for n, want := range cases {
			plan := samplePlan(t)
			plan.Unrecorded = n
			got := text(confirm(t, plan))
			if want == "" {
				require.NotContains(t, got, "unrecorded edits", n)
				continue
			}
			require.Contains(t, got, want, n)
		}
	})

	t.Run("before the first record, the lead names the sidecar's identity and Confirm is enabled", func(t *testing.T) {
		plan := samplePlan(t)
		plan.Authors = nil
		body := confirm(t, plan)
		button := confirmButton.FindStringSubmatch(body)
		require.NotNil(t, button, body)
		require.Empty(t, button[1])
		got := text(body)
		require.Contains(t, got, "Push view feature to origin (https://tenant.atomic.storage/workspaces/ws/projects/p/code) as the sidecar's identity.")
		require.NotContains(t, got, noOriginSayText)
	})

	t.Run("two authors are joined in the lead", func(t *testing.T) {
		plan := samplePlan(t)
		plan.Authors = []repo.Author{alice, {Name: "bob"}}
		got := text(confirm(t, plan))
		require.Contains(t, got, "Push view feature to origin (https://tenant.atomic.storage/workspaces/ws/projects/p/code) as alice, bob.")
	})

	t.Run("Confirm is disabled without an origin", func(t *testing.T) {
		plan := samplePlan(t)
		plan.Origin, plan.CanPush = nil, false
		body := confirm(t, plan)
		button := confirmButton.FindStringSubmatch(body)
		require.NotNil(t, button, body)
		require.Equal(t, " disabled", button[1])
		got := text(body)
		require.Contains(t, got, noOriginSayText)
		require.Contains(t, got, "Push view feature to origin as alice.")
	})

	t.Run("Confirm follows origin alone", func(t *testing.T) {
		plan := samplePlan(t)
		plan.CanPush = false
		body := confirm(t, plan)
		button := confirmButton.FindStringSubmatch(body)
		require.NotNil(t, button, body)
		require.Empty(t, button[1])
	})

	t.Run("the plan's text is escaped", func(t *testing.T) {
		plan := samplePlan(t)
		plan.View = "<b>x</b>"
		plan.Chain = []editor.ViewInfo{{Name: "<b>x</b>", Scope: "draft", Current: true}}
		body := confirm(t, plan)
		require.NotContains(t, body, "<b>")
		require.Contains(t, body, "&lt;b&gt;x&lt;/b&gt; arrives as a draft view.")
	})

	t.Run("the full page with the confirmation in #dialog otherwise", func(t *testing.T) {
		ed := &fakeEditor{tree: sampleTree(t), changes: sampleChanges(), overview: sampleOverview(), plan: samplePlan(t)}
		w := serve(t, newSite(t, ed), http.MethodGet, "/push", nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Header().Values("Vary"), "HX-Request")
		body := w.Body.String()
		require.True(t, isFullPage(body))
		dialog := dialogBlock.FindStringSubmatch(body)
		require.NotNil(t, dialog)
		require.True(t, strings.HasPrefix(dialog[1], `<form class="push-confirm" `), dialog[1])
		require.Equal(t, 1, strings.Count(body, `<form class="push-confirm"`))
		require.Equal(t, 1, ed.pushPlans())
	})

	t.Run("Busy and Locked are a 503 into #flash", func(t *testing.T) {
		for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
			ed := &fakeEditor{planErr: &editor.Refusal{Reason: reason, Message: "busy with <push>; try again"}}
			w := serve(t, newSite(t, ed), http.MethodGet, "/push", htmx)
			requireFlash(t, w, http.StatusServiceUnavailable)
			require.Contains(t, w.Body.String(), "busy with &lt;push&gt;; try again", reason)
		}
	})

	t.Run("any other error goes to the ErrorPage", func(t *testing.T) {
		ed := &fakeEditor{planErr: errors.New("boom <secret>")}
		w := serve(t, newSite(t, ed), http.MethodGet, "/push", htmx)
		requireFlash(t, w, http.StatusInternalServerError)
		require.NotContains(t, w.Body.String(), "secret")

		ed = &fakeEditor{planErr: &editor.Refusal{Reason: editor.ViewChanged, Message: "changed"}}
		w = serve(t, newSite(t, ed), http.MethodGet, "/push", htmx)
		requireFlash(t, w, http.StatusInternalServerError)
	})
}

func TestPushSuccess(t *testing.T) {
	t.Parallel()

	t.Run("with a summary", func(t *testing.T) {
		ed := &fakeEditor{pushed: editor.Pushed{
			View:    "feature",
			Authors: []repo.Author{alice},
			Result:  repo.PushResult{Summary: "Push complete: 3 changes <sent>"},
		}}
		w := postPush(t, ed, field{"view", "feature"})
		got := requireDialog(t, w, http.StatusOK)
		require.Equal(t, "views-changed", w.Header().Get("HX-Trigger"))
		require.Equal(t, "Push "+pushedOnlyText+" Push complete: 3 changes <sent> Close", got)
		require.Contains(t, w.Body.String(), "&lt;sent&gt;")
		require.Equal(t, []editor.PushRequest{{View: "feature"}}, ed.pushes())
	})

	t.Run("up to date", func(t *testing.T) {
		ed := &fakeEditor{pushed: editor.Pushed{
			View:    "feature",
			Authors: []repo.Author{{Name: "bob"}},
			Result:  repo.PushResult{UpToDate: true, Summary: "ignored"},
		}}
		w := postPush(t, ed, field{"view", "feature"})
		got := requireDialog(t, w, http.StatusOK)
		require.Equal(t, "views-changed", w.Header().Get("HX-Trigger"))
		require.Equal(t, "Push Pushed view feature to origin as bob. Already up to date Close", got)
	})

	t.Run("before the first record", func(t *testing.T) {
		ed := &fakeEditor{pushed: editor.Pushed{View: "feature"}}
		w := postPush(t, ed, field{"view", "feature"})
		got := requireDialog(t, w, http.StatusOK)
		require.Equal(t, "Push Pushed view feature to origin as the sidecar's identity. Close", got)
	})

	t.Run("two authors are joined", func(t *testing.T) {
		ed := &fakeEditor{pushed: editor.Pushed{View: "feature", Authors: []repo.Author{alice, {Name: "bob"}}}}
		w := postPush(t, ed, field{"view", "feature"})
		got := requireDialog(t, w, http.StatusOK)
		require.Equal(t, "Push Pushed view feature to origin as alice, bob. Close", got)
	})
}

// pushAtomic is the *repo.Error of every refusal the tests fake: a ✗ line
// and a stage line, each with a '<', and a hint.
func pushAtomic(kind repo.Kind) *repo.Error {
	return &repo.Error{
		Op:      "push",
		Kind:    kind,
		Message: "remote <said> no",
		Stages:  []string{"Failed to <fetch> remote metadata"},
		Hint:    "try <this>",
	}
}

func TestPushRefusals(t *testing.T) {
	t.Parallel()
	blockers := []editor.Blocker{
		{Path: "docs/guide.md", Code: "M", Advice: "record it first"},
		{Path: "notes <1>.md", Code: "?", Advice: "move it"},
	}
	cases := []struct {
		name    string
		refusal *editor.Refusal
		want    string
		absent  []string
	}{
		{
			name:    "Diverged",
			refusal: &editor.Refusal{Reason: editor.Diverged, Message: "the remote has this view with a different scope or parent", Atomic: pushAtomic(repo.Diverged)},
			want:    "the remote already has a view named feature with a different scope or parent. Create a new view from this one and push that instead.",
		},
		{
			name:    "RemoteRejected with no entries",
			refusal: &editor.Refusal{Reason: editor.RemoteRejected, Message: "the remote refused the update", Atomic: pushAtomic(repo.RemoteRejected)},
			want:    `the remote refused the update, probably because it changed. Pull is out of scope here. First save and record every edit here (the changes panel must be empty; pull re-materializes the view and has no dirty-copy guard), then run "atomic pull" in a terminal, resolve, record, and Push again.`,
			absent:  []string{"Before you pull"},
		},
		{
			name:    "RemoteRejected with entries",
			refusal: &editor.Refusal{Reason: editor.RemoteRejected, Message: "the remote refused the update", Atomic: pushAtomic(repo.RemoteRejected), Entries: blockers},
			want:    "the remote refused the update, probably because it changed. Before you pull, record or restore these files: docs/guide.md M notes <1>.md ?",
			absent:  []string{"atomic pull", "Pull is out of scope", "record it first"},
		},
		{
			name:    "Auth",
			refusal: &editor.Refusal{Reason: editor.Auth, Message: "atomic.storage refused the sidecar's identity", Atomic: pushAtomic(repo.Auth)},
			want:    "atomic.storage refused the sidecar's identity. The sidecar's identity must be registered with atomic.storage; ATOMICD_IDENTITY picks which identity the sidecar uses.",
			absent:  []string{"atomic identity"},
		},
		{
			name:    "RemoteNotFound",
			refusal: &editor.Refusal{Reason: editor.RemoteNotFound, Message: "origin's project wasn't found", Atomic: pushAtomic(repo.RemoteNotFound)},
			want:    "project not found, or not visible to the sidecar's identity (atomic.storage answers 404 for private projects). Check the working copy's origin, and that the sidecar's identity is registered with atomic.storage; ATOMICD_IDENTITY picks which identity the sidecar uses.",
			absent:  []string{"atomic identity"},
		},
		{
			name:    "Offline",
			refusal: &editor.Refusal{Reason: editor.Offline, Message: "couldn't reach origin; retry later", Atomic: pushAtomic(repo.Offline)},
			want:    "couldn't reach the remote; retry later. The working copy is unchanged; only recorded changes were involved.",
		},
		{
			name:    "PushFailed",
			refusal: &editor.Refusal{Reason: editor.PushFailed, Message: "atomic couldn't complete the push", Atomic: pushAtomic(repo.PushUnverified)},
			want:    "The push failed: remote <said> no",
			absent:  []string{"atomic couldn't complete the push"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ed := &fakeEditor{pushErr: c.refusal}
			w := postPush(t, ed, field{"view", "feature"})
			got := requireDialog(t, w, http.StatusBadGateway)
			require.Contains(t, got, c.want)
			for _, s := range c.absent {
				require.NotContains(t, got, s)
			}

			body := w.Body.String()
			m := atomicDiv.FindStringSubmatch(body)
			require.NotNil(t, m, body)
			require.Contains(t, m[1], `<p class="message">remote &lt;said&gt; no</p>`)
			require.Contains(t, m[1], `<li>Failed to &lt;fetch&gt; remote metadata</li>`)
			require.Contains(t, m[1], `<p class="hint">Hint: try &lt;this&gt;</p>`)
			require.NotContains(t, body, "<said>")
			require.NotContains(t, body, "<fetch>")
			require.NotContains(t, body, "<this>")
			require.NotContains(t, body, "<1>")
			require.NotContains(t, got, "editor bug")
			require.Equal(t, []editor.PushRequest{{View: "feature"}}, ed.pushes())
		})
	}
}

func TestPushRefusalWithoutAtomic(t *testing.T) {
	t.Parallel()
	ed := &fakeEditor{pushErr: &editor.Refusal{Reason: editor.PushFailed, Message: "atomic couldn't complete the <push>"}}
	w := postPush(t, ed, field{"view", "feature"})
	got := requireDialog(t, w, http.StatusBadGateway)
	require.Contains(t, got, "The push failed: atomic couldn't complete the <push>")
	require.NotContains(t, w.Body.String(), "<push>")
	require.NotContains(t, w.Body.String(), `class="atomic-error"`)
}

func TestPushOtherAnswers(t *testing.T) {
	t.Parallel()

	t.Run("ViewChanged is a 409 in #dialog", func(t *testing.T) {
		ed := &fakeEditor{pushErr: &editor.Refusal{Reason: editor.ViewChanged, Message: "the current view changed outside the editor (now <dev>); reload"}}
		w := postPush(t, ed, field{"view", "feature"})
		got := requireDialog(t, w, http.StatusConflict)
		require.Contains(t, got, "the current view changed outside the editor (now <dev>); reload")
		require.NotContains(t, w.Body.String(), "<dev>")
	})

	t.Run("a form problem is a 422 in #dialog, and nothing is pushed", func(t *testing.T) {
		for name, fields := range map[string][]field{
			"no view":    nil,
			"empty view": {{"view", ""}},
			"two views":  {{"view", "feature"}, {"view", "dev"}},
		} {
			ed := &fakeEditor{}
			w := postPush(t, ed, fields...)
			got := requireDialog(t, w, http.StatusUnprocessableEntity)
			require.Contains(t, got, "the form doesn't say which view to push", name)
			require.Empty(t, ed.pushes(), name)
		}
	})

	t.Run("Busy and Locked are a 503 into #flash", func(t *testing.T) {
		for _, reason := range []editor.Reason{editor.Busy, editor.Locked} {
			ed := &fakeEditor{pushErr: &editor.Refusal{Reason: reason, Message: "busy with push; try again"}}
			w := postPush(t, ed, field{"view", "feature"})
			requireFlash(t, w, http.StatusServiceUnavailable)
			require.Contains(t, w.Body.String(), "busy with push; try again")
			require.Empty(t, w.Header().Get("HX-Trigger"))
		}
	})

	t.Run("an error with no Refusal goes to the ErrorPage", func(t *testing.T) {
		ed := &fakeEditor{pushErr: errors.New("boom <secret>")}
		w := postPush(t, ed, field{"view", "feature"})
		requireFlash(t, w, http.StatusInternalServerError)
		require.NotContains(t, w.Body.String(), "secret")
		require.Contains(t, w.Body.String(), "this is likely an editor bug")
		require.Empty(t, w.Header().Get("HX-Trigger"))
	})

	t.Run("another refusal goes to the ErrorPage", func(t *testing.T) {
		ed := &fakeEditor{pushErr: &editor.Refusal{Reason: editor.Dirty, Message: "dirty"}}
		w := postPush(t, ed, field{"view", "feature"})
		requireFlash(t, w, http.StatusInternalServerError)
	})
}

func TestPushMethods(t *testing.T) {
	t.Parallel()
	h := newSite(t, &fakeEditor{})
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		w := serve(t, h, method, "/push", nil)
		require.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
		require.Equal(t, "GET, HEAD, POST", w.Header().Get("Allow"), method)
	}
}

func TestIndicatorStyle(t *testing.T) {
	t.Parallel()
	css, err := web.StaticFiles().Open("app.css")
	require.NoError(t, err)
	defer css.Close()
	b, err := io.ReadAll(css)
	require.NoError(t, err)
	require.Regexp(t, `(?m)^\.htmx-indicator \{\n  display: none;\n\}`, string(b))
	require.Regexp(t, `\.htmx-request \.htmx-indicator,\n\.htmx-request\.htmx-indicator \{\n  display: block;\n\}`, string(b))
}
