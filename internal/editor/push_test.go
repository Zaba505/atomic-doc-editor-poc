package editor_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// originURL is origin's URL in these tests. Its project name is distinctive
// so that a test can check no error repeats it.
const originURL = "https://atomic.storage/workspaces/acme/projects/secret-project/code"

// remote is a remote named name at originURL.
func remote(t *testing.T, name string) repo.Remote {
	t.Helper()
	u, err := repo.ParseProjectURL(originURL)
	require.NoError(t, err)
	return repo.Remote{Name: name, URL: u, Default: name == "origin"}
}

// pushRepo is a fakeRepo on feature, whose chain is dev → feature, with
// alice as atomic's default identity and origin as its only remote. Its
// Status answers status("feature", entries...).
func pushRepo(t *testing.T, entries ...repo.StatusEntry) *fakeRepo {
	t.Helper()
	return &fakeRepo{
		statuses: []statusResult{{st: status("feature", entries...)}},
		views:    viewList("feature", view("dev", "", "S1", 3), view("feature", "dev", "F1", 5)),
		whoami:   alice,
		remotes:  []repo.Remote{remote(t, "origin")},
	}
}

// pushStates returns each named view's P from an Overview of s.
func pushStates(t *testing.T, s *editor.Service, names ...string) map[string]editor.PushState {
	t.Helper()
	o := overview(t, s, true)
	out := map[string]editor.PushState{}
	for _, n := range names {
		out[n] = infoByName(t, o.Views, n).Push
	}
	return out
}

// countOps returns how many of r's calls were op.
func countOps(r *fakeRepo, op string) int {
	n := 0
	for _, o := range r.Ops() {
		if o == op {
			n++
		}
	}
	return n
}

// TestPushDirtyModel is §5.3's Push column: unrecorded entries never block a
// push, and the plan counts them.
func TestPushDirtyModel(t *testing.T) {
	t.Parallel()
	cases := map[string][]repo.StatusEntry{
		"clean":      nil,
		"modified":   {entry("a.md", "modified", "M")},
		"untracked":  {entry("b.txt", "untracked", "?")},
		"conflicted": {entry("c.md", "conflicted", "C")},
		"all three":  {entry("a.md", "modified", "M"), entry("b.txt", "untracked", "?"), entry("c.md", "conflicted", "C")},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := pushRepo(t, entries...)
			s := newService(t, config(r, &fakeFiles{}))

			plan, err := s.PushPlan(t.Context())
			require.NoError(t, err)
			require.Equal(t, len(entries), plan.Unrecorded)
			require.True(t, plan.CanPush)

			_, err = s.Push(t.Context(), editor.PushRequest{View: "feature"})
			require.NoError(t, err)
			require.Len(t, r.Pushes(), 1)
		})
	}
}

func TestPushRequestAndResult(t *testing.T) {
	t.Parallel()
	result := repo.PushResult{Summary: "Push complete: 2 changes"}
	r := pushRepo(t, entry("a.md", "modified", "M"))
	r.onPush = func(context.Context, repo.PushRequest) (repo.PushResult, error) { return result, nil }
	c := config(r, &fakeFiles{})
	s := newService(t, c)

	got, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
	require.NoError(t, err)
	require.Equal(t, editor.Pushed{View: "feature", Identity: alice, Result: result}, got)
	require.Equal(t, []repo.PushRequest{{Remote: "origin", View: "feature", Identity: "alice", RequestTimeout: c.RequestTimeout}}, r.Pushes())
	require.Equal(t, []string{"Status", "Whoami", "Push", "Views"}, r.Ops())
}

func TestPushStateAfterPush(t *testing.T) {
	t.Parallel()
	t.Run("the pushed chain becomes Pushed and the rest keep their P", func(t *testing.T) {
		t.Parallel()
		cloned := viewList("dev", view("dev", "", "S1", 3))
		r := pushRepo(t)
		r.setViews(viewList("feature",
			view("dev", "", "S2", 4),            // a change recorded since the clone
			view("feature", "dev", "F1", 5),     // created by the editor
			view("other", "", "O2", 2),          // pushed before, changed since
			view("side", "", "X1", 1),           // created by the editor, outside the chain
			view("loose", "", "L1", 1),          // never cloned or pushed
			view("stash/1", "feature", "T1", 6), // a child of feature, outside its chain
		), nil)
		c := config(r, &fakeFiles{})
		c.Cloned = &cloned
		s := newService(t, c)
		s.MarkLocalOnly("feature")
		s.MarkLocalOnly("side")
		s.SetBaselines(viewList("", view("other", "", "O1", 1)), []string{"other"})

		all := []string{"dev", "feature", "other", "side", "loose", "stash/1"}
		require.Equal(t, map[string]editor.PushState{
			"dev":     editor.PushStateUnpushed,
			"feature": editor.PushStateLocalOnly,
			"other":   editor.PushStateUnpushed,
			"side":    editor.PushStateLocalOnly,
			"loose":   editor.PushStateUnknown,
			"stash/1": editor.PushStateUnknown,
		}, pushStates(t, s, all...))

		_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.NoError(t, err)

		require.Equal(t, map[string]editor.PushState{
			"dev":     editor.PushStatePushed,
			"feature": editor.PushStatePushed,
			"other":   editor.PushStateUnpushed,
			"side":    editor.PushStateLocalOnly,
			"loose":   editor.PushStateUnknown,
			"stash/1": editor.PushStateUnknown,
		}, pushStates(t, s, all...))

		r.setViews(viewList("feature",
			view("dev", "", "S3", 6),
			view("feature", "dev", "F1", 5),
		), nil)
		o := overview(t, s, true)
		dev := infoByName(t, o.Views, "dev")
		require.Equal(t, editor.PushStateUnpushed, dev.Push, "a change recorded after the push")
		require.Equal(t, 2, dev.Unpushed)
		require.Equal(t, editor.PushStatePushed, infoByName(t, o.Views, "feature").Push)
	})
	t.Run("views with no baseline become Pushed", func(t *testing.T) {
		t.Parallel()
		r := pushRepo(t)
		s := newService(t, config(r, &fakeFiles{}))
		require.Equal(t, map[string]editor.PushState{
			"dev":     editor.PushStateUnknown,
			"feature": editor.PushStateUnknown,
		}, pushStates(t, s, "dev", "feature"))

		_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.NoError(t, err)

		require.Equal(t, map[string]editor.PushState{
			"dev":     editor.PushStatePushed,
			"feature": editor.PushStatePushed,
		}, pushStates(t, s, "dev", "feature"))
	})
}

func TestPushIdentity(t *testing.T) {
	t.Parallel()
	t.Run("Config.Identity is resolved by name and authenticates", func(t *testing.T) {
		t.Parallel()
		work := repo.Identity{Name: "alice-work", Email: "alice@work.example"}
		r := pushRepo(t)
		r.byName = work
		c := config(r, &fakeFiles{})
		c.Identity = "alice-work"
		s := newService(t, c)

		plan, err := s.PushPlan(t.Context())
		require.NoError(t, err)
		require.Equal(t, &work, plan.Identity)
		require.True(t, plan.CanPush)

		got, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.NoError(t, err)
		require.Equal(t, work, got.Identity)
		require.Equal(t, "alice-work", r.Pushes()[0].Identity)
		require.Zero(t, countOps(r, "Whoami"))
	})
	t.Run("unset, Whoami's identity authenticates", func(t *testing.T) {
		t.Parallel()
		r := pushRepo(t)
		s := newService(t, config(r, &fakeFiles{}))

		plan, err := s.PushPlan(t.Context())
		require.NoError(t, err)
		require.Equal(t, &alice, plan.Identity)

		got, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.NoError(t, err)
		require.Equal(t, alice, got.Identity)
		require.Equal(t, "alice", r.Pushes()[0].Identity)
		require.Zero(t, countOps(r, "IdentityByName"))
	})
	missing := map[string]func(r *fakeRepo, c *editor.Config){
		"ErrNoIdentity from Whoami": func(r *fakeRepo, _ *editor.Config) {
			r.whoamiErr = repo.ErrNoIdentity
		},
		"ErrIdentityNotFound from IdentityByName": func(r *fakeRepo, c *editor.Config) {
			r.byNameErr = fmt.Errorf("identity: %w", repo.ErrIdentityNotFound)
			c.Identity = "nobody"
		},
	}
	for name, set := range missing {
		t.Run(name+" is NoIdentity", func(t *testing.T) {
			t.Parallel()
			r := pushRepo(t)
			c := config(r, &fakeFiles{})
			set(r, &c)
			s := newService(t, c)

			plan, err := s.PushPlan(t.Context())
			require.NoError(t, err)
			require.Nil(t, plan.Identity)
			require.NotNil(t, plan.Origin)
			require.False(t, plan.CanPush)

			_, err = s.Push(t.Context(), editor.PushRequest{View: "feature"})
			ref := asRefusal(t, err)
			require.Equal(t, editor.NoIdentity, ref.Reason)
			require.Equal(t, noIdentityMessage, ref.Message)
			require.Empty(t, r.Pushes())
		})
	}
	t.Run("any other identity error is a failure", func(t *testing.T) {
		t.Parallel()
		boom := &repo.Error{Op: "identity", Kind: repo.Internal, Exit: 1}
		r := pushRepo(t)
		r.byNameErr = fmt.Errorf("identity %q: %w", "alice-work", boom)
		c := config(r, &fakeFiles{})
		c.Identity = "alice-work"
		s := newService(t, c)

		for _, run := range []func() error{
			func() error { _, err := s.PushPlan(t.Context()); return err },
			func() error { _, err := s.Push(t.Context(), editor.PushRequest{View: "feature"}); return err },
		} {
			err := run()
			var ref *editor.Refusal
			require.False(t, errors.As(err, &ref))
			require.ErrorIs(t, err, boom)
			require.NotContains(t, err.Error(), "alice-work")
		}
		require.Empty(t, r.Pushes())
	})
}

func TestPushPlanOrigin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		desc    string
		remotes []string
		origin  bool
	}{
		{"origin and upstream", []string{"upstream", "origin"}, true},
		{"only upstream", []string{"upstream"}, false},
		{"no remote", nil, false},
		{"a name that only folds to origin", []string{"Origin", "origin "}, false},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			r := pushRepo(t)
			r.remotes = nil
			for _, n := range tc.remotes {
				r.remotes = append(r.remotes, remote(t, n))
			}
			s := newService(t, config(r, &fakeFiles{}))

			plan, err := s.PushPlan(t.Context())
			require.NoError(t, err)
			if !tc.origin {
				require.Nil(t, plan.Origin)
				require.False(t, plan.CanPush)
				return
			}
			want := remote(t, "origin")
			require.Equal(t, &want, plan.Origin)
			require.Equal(t, originURL, plan.Origin.URL.String())
			require.True(t, plan.CanPush)
		})
	}
	t.Run("a Remotes failure is a failure that doesn't name the URL", func(t *testing.T) {
		t.Parallel()
		boom := &repo.Error{Op: "remotes", Kind: repo.Internal, Exit: 1}
		r := pushRepo(t)
		r.remotesErr = fmt.Errorf("remote %s: %w", originURL, boom)
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.PushPlan(t.Context())
		var ref *editor.Refusal
		require.False(t, errors.As(err, &ref))
		require.ErrorIs(t, err, boom)
		require.NotContains(t, err.Error(), "secret-project")
	})
}

func TestPushPlan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		main := view("main", "", "M1", 2)
		main.Scope = "shared"
		r := &fakeRepo{
			statuses: []statusResult{{st: status("feature", entry("a.md", "modified", "M"), entry("b.txt", "untracked", "?"))}},
			views: viewList("feature",
				view("dev", "main", "D2", 7),
				view("feature", "dev", "F1", 9),
				main,
				view("other", "", "O1", 1),
			),
			whoami:  alice,
			remotes: []repo.Remote{remote(t, "upstream"), remote(t, "origin")},
		}
		c := config(r, &fakeFiles{})
		s := newService(t, c)
		s.SetBaselines(viewList("", main, view("dev", "main", "D1", 4)), []string{"main", "dev"})
		s.MarkLocalOnly("feature")
		before := pushStates(t, s, "main", "dev", "feature", "other")
		calls := len(r.Calls())

		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.mu.Lock()
		r.onStatus = func(context.Context, int) { cancel() }
		r.mu.Unlock()

		plan, err := s.PushPlan(ctx)
		require.NoError(t, err)

		origin := remote(t, "origin")
		require.Equal(t, editor.PushPlan{
			View: "feature",
			Chain: []editor.ViewInfo{
				{Name: "main", Scope: "shared", ChangeCount: 2, Push: editor.PushStatePushed},
				{Name: "dev", Scope: "draft", Parent: "main", ChangeCount: 7, Push: editor.PushStateUnpushed, Unpushed: 3},
				{Name: "feature", Scope: "draft", Parent: "dev", Current: true, ChangeCount: 9, Push: editor.PushStateLocalOnly},
			},
			Unrecorded: 2,
			Identity:   &alice,
			Origin:     &origin,
			CanPush:    true,
		}, plan)

		planCalls := r.Calls()[calls:]
		var ops []string
		for _, call := range planCalls {
			ops = append(ops, call.Op)
			require.True(t, call.HasDeadline, call.Op)
			require.Equal(t, start.Add(c.CLITimeout), call.Deadline, call.Op)
			require.ErrorIs(t, call.Err, context.Canceled, "%s's context derives from the request's", call.Op)
		}
		require.Equal(t, []string{"Status", "Views", "Whoami", "Remotes"}, ops)
		require.Empty(t, r.Pushes(), "PushPlan never pushes")

		r.mu.Lock()
		r.onStatus = nil
		r.mu.Unlock()
		require.Equal(t, before, pushStates(t, s, "main", "dev", "feature", "other"), "PushPlan changes no baseline")
	})
}

func TestPushViewChanged(t *testing.T) {
	t.Parallel()
	r := pushRepo(t)
	r.statuses = []statusResult{{st: status("dev")}}
	s := newService(t, config(r, &fakeFiles{}))

	_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
	require.Equal(t, editor.ViewChanged, asRefusal(t, err).Reason)
	require.Empty(t, r.Pushes())
	require.Equal(t, []string{"Status"}, r.Ops())
}

// pushBaselineService is a Service over r with a clone baseline for dev and a change
// recorded since, and feature local-only, so that a test can check a failed
// push leaves both as they were.
func pushBaselineService(t *testing.T, r *fakeRepo, f editor.Files) *editor.Service {
	t.Helper()
	cloned := viewList("dev", view("dev", "", "S0", 2))
	c := config(r, f)
	c.Cloned = &cloned
	s := newService(t, c)
	s.MarkLocalOnly("feature")
	return s
}

// unchangedPush is the P of dev and feature that pushBaselineService sets up.
var unchangedPush = map[string]editor.PushState{"dev": editor.PushStateUnpushed, "feature": editor.PushStateLocalOnly}

func TestPushAtomicRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind    repo.Kind
		reason  editor.Reason
		message string // "" for any non-empty summary
	}{
		{repo.Diverged, editor.Diverged, ""},
		{repo.RemoteRejected, editor.RemoteRejected, ""},
		{repo.Auth, editor.Auth, "atomic.storage refused identity alice"},
		{repo.IdentityMissing, editor.Auth, "atomic.storage refused identity alice"},
		{repo.RemoteNotFound, editor.RemoteNotFound, ""},
		{repo.Offline, editor.Offline, ""},
		{repo.Timeout, editor.Offline, ""},
		{repo.PushUnverified, editor.PushFailed, ""},
		{repo.Conflict, editor.PushFailed, ""},
		{repo.Locked, editor.Locked, lockedMessage},
	}
	for _, tc := range cases {
		t.Run(tc.kind.String(), func(t *testing.T) {
			t.Parallel()
			atomicErr := &repo.Error{Op: "push", Kind: tc.kind, Message: "atomic said no", Stages: []string{"Failed to fetch remote metadata"}, Hint: "try again", Exit: 1}
			r := pushRepo(t, entry("a.md", "modified", "M"), entry("b.txt", "untracked", "?"))
			r.onPush = func(context.Context, repo.PushRequest) (repo.PushResult, error) {
				return repo.PushResult{}, fmt.Errorf("run: %w", atomicErr)
			}
			s := pushBaselineService(t, r, onDisk(t, map[string]string{"a.md": "a\n"}))

			_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
			ref := asRefusal(t, err)
			require.Equal(t, tc.reason, ref.Reason)
			require.Same(t, atomicErr, ref.Atomic)
			require.Equal(t, []editor.Blocker{
				{Path: "a.md", Code: "M", Advice: adviceRecordFirst},
				{Path: "b.txt", Code: "?", Advice: adviceUntrackedFile},
			}, ref.Entries)
			if tc.message != "" {
				require.Equal(t, tc.message, ref.Message)
			} else {
				require.NotEmpty(t, ref.Message)
			}
			require.Len(t, r.Pushes(), 1)
			require.Zero(t, countOps(r, "Views"), "a refused push re-reads no views")
			require.Equal(t, unchangedPush, pushStates(t, s, "dev", "feature"))
		})
	}
	t.Run("an entry that can't be classified keeps its path and code", func(t *testing.T) {
		t.Parallel()
		r := pushRepo(t, entry("a.md", "modified", "M"))
		r.onPush = func(context.Context, repo.PushRequest) (repo.PushResult, error) {
			return repo.PushResult{}, &repo.Error{Op: "push", Kind: repo.Offline, Exit: 1}
		}
		f := &fakeFiles{stats: map[string]statResult{"a.md": {err: errors.New("disk on fire")}}}
		s := newService(t, config(r, f))

		_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Offline, ref.Reason)
		require.Equal(t, []editor.Blocker{{Path: "a.md", Code: "M"}}, ref.Entries)
	})
}

func TestPushFailures(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"RemoteNotConfigured":           &repo.Error{Op: "push", Kind: repo.RemoteNotConfigured, Message: "no remote " + originURL, Exit: 1},
		"Internal":                      &repo.Error{Op: "push", Kind: repo.Internal, Message: "alice " + originURL, Exit: 1},
		"Panic":                         &repo.Error{Op: "push", Kind: repo.Panic, Exit: 101},
		"InvalidArgument":               &repo.Error{Op: "push", Kind: repo.InvalidArgument, Exit: 2},
		"CLIMissing":                    &repo.Error{Op: "push", Kind: repo.CLIMissing, Exit: -1},
		"ErrSchema":                     fmt.Errorf("push output: %w", repo.ErrSchema),
		"ErrSchema in a refusal's Kind": &repo.Error{Op: "push", Kind: repo.PushUnverified, Exit: 0, Err: repo.ErrSchema},
		"not a repo.Error":              errors.New("pushing alice to " + originURL + " broke"),
	}
	for name, boom := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := pushRepo(t, entry("a.md", "modified", "M"))
			r.onPush = func(context.Context, repo.PushRequest) (repo.PushResult, error) {
				return repo.PushResult{}, fmt.Errorf("push %s as %s: %w", originURL, "alice", boom)
			}
			s := pushBaselineService(t, r, onDisk(t, map[string]string{"a.md": "a\n"}))

			_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
			require.Error(t, err)
			var ref *editor.Refusal
			require.False(t, errors.As(err, &ref), "a failure, not a refusal")
			require.ErrorIs(t, err, boom)
			for _, secret := range []string{"alice", originURL, "secret-project", "atomic.storage"} {
				require.NotContains(t, err.Error(), secret)
			}
			require.Zero(t, countOps(r, "Views"))
			require.Equal(t, unchangedPush, pushStates(t, s, "dev", "feature"))
		})
	}
	t.Run("a Status failure pushes nothing", func(t *testing.T) {
		t.Parallel()
		boom := &repo.Error{Op: "status", Kind: repo.Internal, Exit: 1}
		r := pushRepo(t)
		r.statuses = []statusResult{{err: boom}}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.ErrorIs(t, err, boom)
		require.Empty(t, r.Pushes())
	})
}

func TestPushViewsFailAfterPush(t *testing.T) {
	t.Parallel()
	r := pushRepo(t)
	s := pushBaselineService(t, r, &fakeFiles{})
	require.Equal(t, unchangedPush, pushStates(t, s, "dev", "feature"))
	list := r.views
	r.setViews(repo.ViewList{}, &repo.Error{Op: "views", Kind: repo.Internal, Exit: 1})

	got, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
	require.NoError(t, err)
	require.Equal(t, editor.Pushed{View: "feature", Identity: alice}, got)
	require.Len(t, r.Pushes(), 1)

	r.setViews(list, nil)
	require.Equal(t, unchangedPush, pushStates(t, s, "dev", "feature"))
}

func TestPushContext(t *testing.T) {
	t.Parallel()
	t.Run("the push outlives the request and has PushTimeout", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var (
				errAfterCancel error
				deadline       time.Time
				hasDeadline    bool
			)
			r := pushRepo(t)
			r.onPush = func(pctx context.Context, _ repo.PushRequest) (repo.PushResult, error) {
				cancel()
				errAfterCancel = pctx.Err()
				deadline, hasDeadline = pctx.Deadline()
				return repo.PushResult{}, nil
			}
			c := config(r, &fakeFiles{})
			s := newService(t, c)
			start := time.Now()

			_, err := s.Push(ctx, editor.PushRequest{View: "feature"})
			require.NoError(t, err)
			require.NoError(t, errAfterCancel, "the push's context doesn't derive from the request's")
			require.True(t, hasDeadline)
			require.Equal(t, start.Add(c.PushTimeout), deadline)

			calls := r.Calls()
			require.Equal(t, []string{"Status", "Whoami", "Push", "Views"}, r.Ops())
			for _, call := range []call{calls[0], calls[1], calls[3]} {
				require.True(t, call.HasDeadline, call.Op)
				require.Equal(t, start.Add(c.CLITimeout), call.Deadline, call.Op)
			}
			require.NoError(t, calls[3].Err, "the Views after the push runs under the lifetime")
		})
	})
	t.Run("the push ends at PushTimeout", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := pushRepo(t)
			r.onPush = func(pctx context.Context, _ repo.PushRequest) (repo.PushResult, error) {
				<-pctx.Done()
				return repo.PushResult{}, &repo.Error{Op: "push", Kind: repo.Timeout, Err: pctx.Err()}
			}
			c := config(r, &fakeFiles{})
			s := newService(t, c)
			start := time.Now()

			_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
			require.Equal(t, editor.Offline, asRefusal(t, err).Reason)
			require.Equal(t, start.Add(c.PushTimeout), time.Now())
		})
	})
	t.Run("cancelling the lifetime cancels the push", func(t *testing.T) {
		t.Parallel()
		lifetime, stop := context.WithCancel(context.Background())
		defer stop()
		var errAfterStop error
		r := pushRepo(t)
		r.onPush = func(pctx context.Context, _ repo.PushRequest) (repo.PushResult, error) {
			stop()
			errAfterStop = pctx.Err()
			return repo.PushResult{}, nil
		}
		c := config(r, &fakeFiles{})
		c.Lifetime = lifetime
		s := newService(t, c)

		_, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
		require.NoError(t, err)
		require.ErrorIs(t, errAfterStop, context.Canceled)
	})
}

func TestPushBusy(t *testing.T) {
	t.Parallel()
	seconds := map[string]func(s *editor.Service) error{
		"Tree": func(s *editor.Service) error {
			_, err := s.Tree(context.Background())
			return err
		},
		"PushPlan": func(s *editor.Service) error {
			_, err := s.PushPlan(context.Background())
			return err
		},
		"Push": func(s *editor.Service) error {
			_, err := s.Push(context.Background(), editor.PushRequest{View: "feature"})
			return err
		},
	}
	for second, run := range seconds {
		t.Run(second, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				unblock := make(chan struct{})
				r := pushRepo(t)
				r.onPush = func(context.Context, repo.PushRequest) (repo.PushResult, error) {
					<-unblock
					return repo.PushResult{}, nil
				}
				c := config(r, &fakeFiles{listing: workspace.Listing{}})
				s := newService(t, c)

				first := make(chan error, 1)
				go func() {
					_, err := s.Push(context.Background(), editor.PushRequest{View: "feature"})
					first <- err
				}()
				synctest.Wait()

				start := time.Now()
				err := run(s)
				ref := asRefusal(t, err)
				require.Equal(t, editor.Busy, ref.Reason)
				require.Equal(t, "busy with push; try again", ref.Message)
				require.Equal(t, start.Add(c.LockWait), time.Now(), "the second call waited LockWait")

				close(unblock)
				require.NoError(t, <-first)
				require.Len(t, r.Pushes(), 1)
				require.Equal(t, []string{"Status", "Whoami", "Push", "Views"}, r.Ops())
			})
		})
	}
}

func TestPushPlanHoldsTheSemaphore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		r := pushRepo(t)
		r.onStatus = func(_ context.Context, n int) {
			if n == 0 {
				<-unblock
			}
		}
		s := newService(t, config(r, &fakeFiles{}))

		done := make(chan error, 1)
		go func() {
			_, err := s.PushPlan(context.Background())
			done <- err
		}()
		synctest.Wait()

		_, err := s.Tree(context.Background())
		ref := asRefusal(t, err)
		require.Equal(t, editor.Busy, ref.Reason)
		require.Equal(t, "busy with push plan; try again", ref.Message)

		close(unblock)
		require.NoError(t, <-done)
	})
}
