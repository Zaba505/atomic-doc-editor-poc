package editor_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The messages and advice of SwitchView's and CreateView's refusals, written
// out once.
const (
	dirtyMessage      = "the working copy has unrecorded changes"
	adviceRecordFirst = "record it first"
	adviceHiddenPath  = "managed by Atomic: record or restore it with the CLI"
)

// atomicError is a *repo.Error of kind for op.
func atomicError(op string, kind repo.Kind) *repo.Error {
	return &repo.Error{Op: op, Kind: kind, Message: "atomic said no", Exit: 1, Err: errors.New("exit status 1")}
}

// twoViews lists dev, the current view, and feature.
func twoViews() repo.ViewList {
	return viewList("dev", view("dev", "", "S1", 3), view("feature", "dev", "S2", 4))
}

func TestSwitchFailed(t *testing.T) {
	t.Parallel()
	re := atomicError("view switch", repo.Internal)
	err := fmt.Errorf("run: %w", re)
	failed := &editor.SwitchFailed{Current: "dev", Err: err}
	require.Equal(t, "editor: view switch failed: "+err.Error(), failed.Error())
	require.Same(t, err, failed.Unwrap())
	var got *repo.Error
	require.ErrorAs(t, failed, &got)
	require.Same(t, re, got)

	require.Equal(t, "editor: view switch failed", (&editor.SwitchFailed{}).Error(), "a nil Err doesn't panic")
}

func TestSwitchViewDirty(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		entry  repo.StatusEntry
		stat   statResult
		advice string
	}{
		{"an unrecorded M entry", entry("a.md", "modified", "M"), regular(3), adviceRecordFirst},
		{"a C entry", entry("c.md", "conflicted", "C"), regular(3), adviceMarkers},
		{"a ? entry", entry("u.md", "untracked", "?"), regular(3), adviceUntrackedFile},
		{"a D entry", entry("d.md", "deleted", "D"), statResult{err: fs.ErrNotExist}, adviceUseCLI},
		{"a zero-byte entry", entry("z.md", "modified", "M"), regular(0), adviceEmptyFile},
		{"a hidden-path entry", entry(".vault/x.md", "modified", "M"), regular(3), adviceHiddenPath},
	}
	for _, tc := range cases {
		t.Run(tc.name+" blocks the switch", func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev", tc.entry)}}}
			f := &fakeFiles{stats: map[string]statResult{tc.entry.Path: tc.stat}}
			s := newService(t, config(r, f))

			_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
			ref := asRefusal(t, err)
			require.Equal(t, editor.Dirty, ref.Reason)
			require.Equal(t, dirtyMessage, ref.Message)
			require.Nil(t, ref.Atomic)
			require.Equal(t, []editor.Blocker{{Path: tc.entry.Path, Code: tc.entry.Code, Advice: tc.advice}}, ref.Entries)
			require.Equal(t, []string{"Views", "Status"}, r.Ops(), "Repo.SwitchView isn't called")
		})
	}

	t.Run("every entry is listed, in Status order", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev",
			entry("u.md", "untracked", "?"),
			entry("a.md", "modified", "M"),
			entry("c.md", "conflicted", "C"),
		)}}}
		f := &fakeFiles{stats: map[string]statResult{"a.md": regular(2)}}
		s := newService(t, config(r, f))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Dirty, ref.Reason)
		require.Equal(t, []editor.Blocker{
			{Path: "u.md", Code: "?", Advice: adviceUntrackedFile},
			{Path: "a.md", Code: "M", Advice: adviceRecordFirst},
			{Path: "c.md", Code: "C", Advice: adviceMarkers},
		}, ref.Entries)
		require.Equal(t, []string{"Views", "Status"}, r.Ops())
	})

	t.Run("a Stat failure while listing the blockers is a failure", func(t *testing.T) {
		t.Parallel()
		statErr := errors.New("disk on fire")
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}}
		f := &fakeFiles{stats: map[string]statResult{"a.md": {err: statErr}}}
		s := newService(t, config(r, f))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.ErrorIs(t, err, statErr)
		require.Equal(t, []string{"Views", "Status"}, r.Ops())
	})

	t.Run("an empty Status switches", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}, {st: status("feature")}}}
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.NoError(t, err)
		require.Equal(t, editor.Switched{From: "dev", To: "feature"}, got)
		require.Equal(t, []string{"Views", "Status", "SwitchView", "Status"}, r.Ops())
		require.Equal(t, "feature", r.Calls()[2].Arg)
	})
}

func TestSwitchViewNames(t *testing.T) {
	t.Parallel()

	t.Run("names are compared byte for byte", func(t *testing.T) {
		t.Parallel()
		for _, to := range []string{"Feature", " feature", "feature "} {
			r := &fakeRepo{views: viewList("dev", view("dev", "", "", 0), view("feature", "dev", "", 0)), statuses: []statusResult{{st: status("dev")}}}
			s := newService(t, config(r, &fakeFiles{}))

			_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: to})
			ref := asRefusal(t, err)
			require.Equal(t, editor.ViewNotFound, ref.Reason, to)
			require.Equal(t, "there is no view named "+to, ref.Message)
			require.Equal(t, []string{"Views"}, r.Ops(), "a refusal calls nothing after it")
		}
	})

	t.Run("a listed name the editor wouldn't create still switches", func(t *testing.T) {
		t.Parallel()
		require.Error(t, repo.ValidNewViewName("my view"))
		r := &fakeRepo{
			views:    viewList("dev", view("dev", "", "", 0), view("my view", "dev", "", 0)),
			statuses: []statusResult{{st: status("dev")}, {st: status("my view")}},
		}
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "my view"})
		require.NoError(t, err)
		require.Equal(t, "my view", got.To)
		require.Equal(t, []string{"Views", "Status", "SwitchView", "Status"}, r.Ops())
		require.Equal(t, "my view", r.Calls()[2].Arg)
	})

	t.Run("To == From is a no-op with no Status call", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}}
		f := &fakeFiles{stats: map[string]statResult{"a.md": regular(3)}}
		s := newService(t, config(r, f))

		got, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "dev", Open: mustPath(t, "a.md")})
		require.NoError(t, err)
		require.Equal(t, editor.Switched{From: "dev", To: "dev", NoOp: true, OpenExists: true}, got)
		require.Equal(t, []string{"Views"}, r.Ops())
	})

	t.Run("a To that isn't listed is ViewNotFound even when it equals From", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews()}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "gone", To: "gone"})
		require.Equal(t, editor.ViewNotFound, asRefusal(t, err).Reason)
	})
}

func TestSwitchViewErrors(t *testing.T) {
	t.Parallel()

	t.Run("a view mismatch is ViewChanged, naming status.View", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("feature")}}}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.ViewChanged, ref.Reason)
		require.Equal(t, "the current view changed outside the editor (now feature); reload", ref.Message)
		require.Equal(t, []string{"Views", "Status"}, r.Ops())
	})

	t.Run("atomic's UnrecordedChanges is Dirty, with Entries from a fresh Status", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.UnrecordedChanges)
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}, {st: status("dev", entry("a.md", "modified", "M"))}},
			onSwitch: func(context.Context, string) error { return fmt.Errorf("run: %w", re) },
		}
		f := &fakeFiles{stats: map[string]statResult{"a.md": regular(3)}}
		s := newService(t, config(r, f))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Dirty, ref.Reason)
		require.Equal(t, dirtyMessage, ref.Message)
		require.Same(t, re, ref.Atomic)
		require.Equal(t, []editor.Blocker{{Path: "a.md", Code: "M", Advice: adviceRecordFirst}}, ref.Entries)
		require.Equal(t, []string{"Views", "Status", "SwitchView", "Status"}, r.Ops())
	})

	t.Run("atomic's UnrecordedChanges has no Entries when the fresh Status fails", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.UnrecordedChanges)
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}, {err: errors.New("status broke")}},
			onSwitch: func(context.Context, string) error { return re },
		}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Dirty, ref.Reason)
		require.Same(t, re, ref.Atomic)
		require.Empty(t, ref.Entries)
	})

	t.Run("atomic's ViewNotFound is ViewNotFound", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.ViewNotFound)
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}},
			onSwitch: func(context.Context, string) error { return re },
		}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.ViewNotFound, ref.Reason)
		require.Equal(t, "there is no view named feature", ref.Message)
		require.Same(t, re, ref.Atomic)
		require.Equal(t, []string{"Views", "Status", "SwitchView"}, r.Ops())
	})

	t.Run("atomic's Locked is Locked", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.Locked)
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}},
			onSwitch: func(context.Context, string) error { return re },
		}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Locked, ref.Reason)
		require.Equal(t, lockedMessage, ref.Message)
		require.Same(t, re, ref.Atomic)
	})

	for _, kind := range []repo.Kind{repo.Internal, repo.Timeout, repo.Unavailable} {
		t.Run("atomic's "+kind.String()+" is a *SwitchFailed with Current from a fresh Status", func(t *testing.T) {
			t.Parallel()
			re := atomicError("view switch", kind)
			r := &fakeRepo{
				views:    twoViews(),
				statuses: []statusResult{{st: status("dev")}, {st: status("dev")}},
				onSwitch: func(context.Context, string) error { return fmt.Errorf("run: %w", re) },
			}
			s := newService(t, config(r, &fakeFiles{}))

			_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
			var ref *editor.Refusal
			require.False(t, errors.As(err, &ref), "a failure, not a refusal")
			var failed *editor.SwitchFailed
			require.ErrorAs(t, err, &failed)
			require.Equal(t, "dev", failed.Current)
			var got *repo.Error
			require.ErrorAs(t, err, &got)
			require.Same(t, re, got)
			require.Equal(t, []string{"Views", "Status", "SwitchView", "Status"}, r.Ops())
		})
	}

	t.Run("a *SwitchFailed's Current is empty when the fresh Status fails", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.Internal)
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}, {err: errors.New("status broke")}},
			onSwitch: func(context.Context, string) error { return re },
		}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		var failed *editor.SwitchFailed
		require.ErrorAs(t, err, &failed)
		require.Empty(t, failed.Current)
		require.ErrorIs(t, err, re)
	})

	t.Run("a non-atomic error is a *SwitchFailed too", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("runner broke")
		r := &fakeRepo{
			views:    twoViews(),
			statuses: []statusResult{{st: status("dev")}, {st: status("feature")}},
			onSwitch: func(context.Context, string) error { return boom },
		}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		var failed *editor.SwitchFailed
		require.ErrorAs(t, err, &failed)
		require.Equal(t, "feature", failed.Current)
		require.ErrorIs(t, err, boom)
	})

	t.Run("a Views failure is a failure and a Locked Views is Locked", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("views broke")
		r := &fakeRepo{viewsErr: boom}
		s := newService(t, config(r, &fakeFiles{}))
		_, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.ErrorIs(t, err, boom)
		require.Equal(t, []string{"Views"}, r.Ops())

		r = &fakeRepo{viewsErr: atomicError("view list", repo.Locked)}
		s = newService(t, config(r, &fakeFiles{}))
		_, err = s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.Equal(t, editor.Locked, asRefusal(t, err).Reason)
	})

	t.Run("success reports status.View, or To when the re-read fails", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}, {st: status("elsewhere")}}}
		s := newService(t, config(r, &fakeFiles{}))
		got, err := s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.NoError(t, err)
		require.Equal(t, "elsewhere", got.To)

		r = &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}, {err: errors.New("status broke")}}}
		s = newService(t, config(r, &fakeFiles{}))
		got, err = s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.NoError(t, err)
		require.Equal(t, editor.Switched{From: "dev", To: "feature"}, got)
	})
}

func TestSwitchViewOpenExists(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stat *statResult // nil: no Open
		want bool
	}{
		{"Stat succeeds", &statResult{info: fileInfo{size: 3, mode: 0o644}}, true},
		{"fs.ErrNotExist", &statResult{err: fs.ErrNotExist}, false},
		{"workspace.ErrNotRegular", &statResult{err: workspace.ErrNotRegular}, false},
		{"another Stat error", &statResult{err: errors.New("disk on fire")}, false},
		{"no open file", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}, {st: status("feature")}}}
			f := &fakeFiles{stats: map[string]statResult{}}
			req := editor.SwitchRequest{From: "dev", To: "feature"}
			if tc.stat != nil {
				f.stats["docs/a.md"] = *tc.stat
				req.Open = mustPath(t, "docs/a.md")
			}
			s := newService(t, config(r, f))

			got, err := s.SwitchView(t.Context(), req)
			require.NoError(t, err, "a Stat error never fails the call")
			require.Equal(t, tc.want, got.OpenExists)
			if tc.stat == nil {
				require.Empty(t, f.Ops(), "no Open, no Stat")
				return
			}
			require.Equal(t, []call{{Op: "Stat", Arg: "docs/a.md"}}, f.Calls())
		})
	}
}

// createRepo is a fakeRepo whose CreateView adds the view to its list with
// the given change count.
func createRepo(statuses []statusResult, count int) *fakeRepo {
	r := &fakeRepo{views: twoViews(), statuses: statuses}
	r.onCreate = func(_ context.Context, name, from string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		list := twoViews()
		list.Views = append(list.Views, view(name, from, "S3", count))
		r.views = list
		return nil
	}
	return r
}

func TestCreateViewDirtyModel(t *testing.T) {
	t.Parallel()
	dirty := status("dev", entry("a.md", "modified", "M"), entry("u.md", "untracked", "?"))
	dirtyFiles := func() *fakeFiles { return &fakeFiles{stats: map[string]statResult{"a.md": regular(3)}} }

	t.Run("dirty, no switch: created with no gate", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: dirty}}, 3)
		s := newService(t, config(r, dirtyFiles()))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.NoError(t, err)
		require.Equal(t, editor.CreatedView{Name: "draft", From: "dev", Seeded: 3, SeededKnown: true}, got)
		require.Equal(t, []string{"Status", "Views", "CreateView", "Views"}, r.Ops())
		require.Equal(t, "draft from dev", r.Calls()[2].Arg)
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})

	t.Run("dirty, switch: created but not switched", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: dirty}}, 3)
		s := newService(t, config(r, dirtyFiles()))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err, "the view exists")
		require.False(t, got.Switched)
		ref := asRefusal(t, got.NotSwitched)
		require.Equal(t, editor.Dirty, ref.Reason)
		require.Equal(t, dirtyMessage, ref.Message)
		require.Equal(t, []editor.Blocker{
			{Path: "a.md", Code: "M", Advice: adviceRecordFirst},
			{Path: "u.md", Code: "?", Advice: adviceUntrackedFile},
		}, ref.Entries)
		require.Equal(t, []string{"Status", "Views", "CreateView", "Views", "Status"}, r.Ops())
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})

	t.Run("clean, switch: created, then switched", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("dev")}}, 3)
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err)
		require.Equal(t, editor.CreatedView{Name: "draft", From: "dev", Seeded: 3, SeededKnown: true, Switched: true}, got)
		require.Equal(t, []string{"Status", "Views", "CreateView", "Views", "Status", "SwitchView"}, r.Ops())
		calls := r.Calls()
		require.Equal(t, "draft from dev", calls[2].Arg)
		require.Equal(t, "draft", calls[5].Arg)
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})
}

func TestCreateViewSwitchErrors(t *testing.T) {
	t.Parallel()

	t.Run("a view changed before the switch is a ViewChanged in NotSwitched", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("dev")}, {st: status("other")}}, 3)
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err)
		require.False(t, got.Switched)
		require.Equal(t, editor.ViewChanged, asRefusal(t, got.NotSwitched).Reason)
		require.Equal(t, []string{"Status", "Views", "CreateView", "Views", "Status"}, r.Ops())
	})

	t.Run("a failed Status before the switch is that failure in NotSwitched", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("status broke")
		r := createRepo([]statusResult{{st: status("dev")}, {err: boom}, {st: status("dev")}}, 3)
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err, "the view exists")
		require.False(t, got.Switched)
		require.ErrorIs(t, got.NotSwitched, boom)
		var ref *editor.Refusal
		require.False(t, errors.As(got.NotSwitched, &ref), "neither a refusal")
		var failed *editor.SwitchFailed
		require.False(t, errors.As(got.NotSwitched, &failed), "nor a *SwitchFailed")
		require.Equal(t, []string{"Status", "Views", "CreateView", "Views", "Status"}, r.Ops())
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})

	t.Run("a failed switch is a *SwitchFailed in NotSwitched", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.Internal)
		r := createRepo([]statusResult{{st: status("dev")}}, 3)
		r.onSwitch = func(context.Context, string) error { return re }
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err)
		require.False(t, got.Switched)
		var failed *editor.SwitchFailed
		require.ErrorAs(t, got.NotSwitched, &failed)
		require.Equal(t, "dev", failed.Current)
		require.ErrorIs(t, got.NotSwitched, re)
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})

	t.Run("a raced UnrecordedChanges is a Dirty in NotSwitched", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view switch", repo.UnrecordedChanges)
		r := createRepo([]statusResult{{st: status("dev")}, {st: status("dev")}, {st: status("dev", entry("a.md", "modified", "M"))}}, 3)
		r.onSwitch = func(context.Context, string) error { return re }
		s := newService(t, config(r, &fakeFiles{stats: map[string]statResult{"a.md": regular(1)}}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err)
		ref := asRefusal(t, got.NotSwitched)
		require.Equal(t, editor.Dirty, ref.Reason)
		require.Same(t, re, ref.Atomic)
		require.Equal(t, []editor.Blocker{{Path: "a.md", Code: "M", Advice: adviceRecordFirst}}, ref.Entries)
	})
}

func TestCreateViewInvalidName(t *testing.T) {
	t.Parallel()
	names := map[string]string{
		"a tab":          "with\ttab",
		"é":              "café",
		"a leading -":    "-draft",
		"..":             "a..b",
		"a trailing dot": "draft.",
		"101 characters": strings.Repeat("a", 101),
		"empty":          "",
	}
	for label, name := range names {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			want := repo.ValidNewViewName(name)
			require.Error(t, want)
			r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}}
			f := &fakeFiles{}
			s := newService(t, config(r, f))

			_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: name, Switch: true})
			ref := asRefusal(t, err)
			require.Equal(t, editor.InvalidViewName, ref.Reason)
			require.Equal(t, want.Error(), ref.Message)
			require.Empty(t, r.Calls(), "no Repo call")
			require.Empty(t, f.Ops(), "no Files call")
		})
	}
	t.Run("100 characters is a valid name", func(t *testing.T) {
		t.Parallel()
		name := strings.Repeat("a", 100)
		r := createRepo([]statusResult{{st: status("dev")}}, 0)
		s := newService(t, config(r, &fakeFiles{}))
		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: name})
		require.NoError(t, err)
	})
}

func TestCreateViewGates(t *testing.T) {
	t.Parallel()

	t.Run("a view mismatch is ViewChanged, and nothing is created", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("feature")}}, 0)
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.ViewChanged, ref.Reason)
		require.Equal(t, "the current view changed outside the editor (now feature); reload", ref.Message)
		require.Equal(t, []string{"Status"}, r.Ops())
	})

	t.Run("a name Views() lists exactly is ViewExists", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("dev")}}, 0)
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "feature", Switch: true})
		ref := asRefusal(t, err)
		require.Equal(t, editor.ViewExists, ref.Reason)
		require.Equal(t, "a view named feature already exists", ref.Message)
		require.Nil(t, ref.Atomic)
		require.Equal(t, []string{"Status", "Views"}, r.Ops())
		require.NotEqual(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "feature").Push)
	})

	t.Run("a name that differs only in case isn't ViewExists", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("dev")}}, 0)
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "Feature"})
		require.NoError(t, err)
	})

	t.Run("a raced ViewExists is ViewExists, carrying atomic's error", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view create", repo.ViewExists)
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}, onCreate: func(context.Context, string, string) error { return re }}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		ref := asRefusal(t, err)
		require.Equal(t, editor.ViewExists, ref.Reason)
		require.Equal(t, "a view named draft already exists", ref.Message)
		require.Same(t, re, ref.Atomic)
		require.Equal(t, []string{"Status", "Views", "CreateView"}, r.Ops())
	})

	t.Run("a Locked create is Locked", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view create", repo.Locked)
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}, onCreate: func(context.Context, string, string) error { return re }}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.Locked, ref.Reason)
		require.Same(t, re, ref.Atomic)
	})

	t.Run("another create error is a failure that wraps it, and marks nothing", func(t *testing.T) {
		t.Parallel()
		re := atomicError("view create", repo.Internal)
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}, onCreate: func(context.Context, string, string) error { return re }}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		var ref *editor.Refusal
		require.False(t, errors.As(err, &ref), "a failure, not a refusal")
		require.ErrorIs(t, err, re)
		require.Equal(t, []string{"Status", "Views", "CreateView"}, r.Ops())
	})

	t.Run("a Status or Views failure before the create is a failure", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("status broke")
		r := &fakeRepo{statuses: []statusResult{{err: boom}}}
		s := newService(t, config(r, &fakeFiles{}))
		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.ErrorIs(t, err, boom)
		require.Equal(t, []string{"Status"}, r.Ops())

		boom = errors.New("views broke")
		r = &fakeRepo{statuses: []statusResult{{st: status("dev")}}, viewsErr: boom}
		s = newService(t, config(r, &fakeFiles{}))
		_, err = s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.ErrorIs(t, err, boom)
		require.Equal(t, []string{"Status", "Views"}, r.Ops())
	})
}

func TestCreateViewSeeded(t *testing.T) {
	t.Parallel()

	t.Run("Seeded comes from Views() after the create", func(t *testing.T) {
		t.Parallel()
		r := createRepo([]statusResult{{st: status("dev")}}, 7)
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.NoError(t, err)
		require.Equal(t, 7, got.Seeded)
		require.True(t, got.SeededKnown)
	})

	t.Run("a failed read leaves SeededKnown false, and the view is still local-only", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}}
		r.onCreate = func(context.Context, string, string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.viewsErr = errors.New("views broke")
			return nil
		}
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.NoError(t, err)
		require.Equal(t, editor.CreatedView{Name: "draft", From: "dev"}, got)

		r.mu.Lock()
		r.viewsErr = nil
		r.views = viewList("dev", view("dev", "", "S1", 3), view("draft", "dev", "S1", 3))
		r.mu.Unlock()
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, overview(t, s, false).Views, "draft").Push)
	})

	t.Run("a read that doesn't list the view leaves SeededKnown false", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{views: twoViews(), statuses: []statusResult{{st: status("dev")}}}
		s := newService(t, config(r, &fakeFiles{}))

		got, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft"})
		require.NoError(t, err)
		require.False(t, got.SeededKnown)
		require.Zero(t, got.Seeded)
	})
}

func TestViewsContext(t *testing.T) {
	t.Parallel()

	t.Run("a cancelled request context cancels neither SwitchView nor CreateView", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			r := createRepo([]statusResult{{st: status("dev")}}, 0)
			c := config(r, &fakeFiles{})
			s := newService(t, c)

			_, err := s.CreateView(ctx, editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
			require.NoError(t, err, "the fakes ignore their context")
			_, err = s.SwitchView(ctx, editor.SwitchRequest{From: "dev", To: "feature"})
			require.NoError(t, err)

			var mutations int
			for _, call := range r.Calls() {
				switch call.Op {
				case "CreateView", "SwitchView":
					mutations++
					require.NoError(t, call.Err, "%s doesn't derive from the request", call.Op)
					require.True(t, call.HasDeadline, call.Op)
					require.Equal(t, start.Add(c.RPCTimeout), call.Deadline, call.Op)
				default:
					require.ErrorIs(t, call.Err, context.Canceled, "%s runs under the request", call.Op)
				}
			}
			require.Equal(t, 3, mutations)
		})
	})

	t.Run("cancelling Lifetime cancels the switch and the create", func(t *testing.T) {
		t.Parallel()
		lifetime, stop := context.WithCancel(context.Background())
		stop()
		r := createRepo([]statusResult{{st: status("dev")}}, 0)
		c := config(r, &fakeFiles{})
		c.Lifetime = lifetime
		s := newService(t, c)

		_, err := s.CreateView(t.Context(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
		require.NoError(t, err)
		_, err = s.SwitchView(t.Context(), editor.SwitchRequest{From: "dev", To: "feature"})
		require.NoError(t, err)
		for _, call := range r.Calls() {
			switch call.Op {
			case "CreateView", "SwitchView":
				require.ErrorIs(t, call.Err, context.Canceled, call.Op)
			default:
				require.NoError(t, call.Err, call.Op)
			}
		}
	})
}

func TestViewsBusy(t *testing.T) {
	t.Parallel()
	ops := map[string]func(s *editor.Service) error{
		"SwitchView": func(s *editor.Service) error {
			_, err := s.SwitchView(context.Background(), editor.SwitchRequest{From: "dev", To: "feature"})
			return err
		},
		"CreateView": func(s *editor.Service) error {
			_, err := s.CreateView(context.Background(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
			return err
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				unblock := make(chan struct{})
				r := createRepo([]statusResult{{st: status("dev")}}, 0)
				r.onStatus = func(_ context.Context, n int) {
					if n == 0 {
						<-unblock
					}
				}
				c := config(r, &fakeFiles{})
				s := newService(t, c)

				first := make(chan error, 1)
				go func() {
					_, err := s.Changes(context.Background())
					first <- err
				}()
				synctest.Wait()

				type result struct {
					err error
					at  time.Time
				}
				start := time.Now()
				second := make(chan result, 1)
				go func() {
					err := op(s)
					second <- result{err: err, at: time.Now()}
				}()
				res := <-second
				ref := asRefusal(t, res.err)
				require.Equal(t, editor.Busy, ref.Reason)
				require.Equal(t, "busy with changes; try again", ref.Message)
				require.Equal(t, start.Add(c.LockWait), res.at, "it waited LockWait")
				require.Empty(t, r.Calls(), "the first Status is still running and nothing else was called")

				close(unblock)
				require.NoError(t, <-first)
			})
		})
	}
}

func TestViewsHoldTheSemaphore(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"view switch", "view create"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				unblock := make(chan struct{})
				r := createRepo([]statusResult{{st: status("dev")}}, 0)
				r.onSwitch = func(context.Context, string) error {
					<-unblock
					return nil
				}
				s := newService(t, config(r, &fakeFiles{}))

				done := make(chan error, 1)
				go func() {
					var err error
					if op == "view switch" {
						_, err = s.SwitchView(context.Background(), editor.SwitchRequest{From: "dev", To: "feature"})
					} else {
						_, err = s.CreateView(context.Background(), editor.CreateViewRequest{From: "dev", Name: "draft", Switch: true})
					}
					done <- err
				}()
				synctest.Wait()

				_, err := s.Tree(context.Background())
				ref := asRefusal(t, err)
				require.Equal(t, editor.Busy, ref.Reason)
				require.Equal(t, "busy with "+op+"; try again", ref.Message)

				close(unblock)
				require.NoError(t, <-done)

				start := time.Now()
				_, err = s.SwitchView(context.Background(), editor.SwitchRequest{From: "dev", To: "nowhere"})
				require.Equal(t, editor.ViewNotFound, asRefusal(t, err).Reason)
				_, err = s.CreateView(context.Background(), editor.CreateViewRequest{From: "dev", Name: "-bad"})
				require.Equal(t, editor.InvalidViewName, asRefusal(t, err).Reason)
				_, err = s.Tree(context.Background())
				require.NoError(t, err, "the semaphore was released after a success and after a refusal")
				require.Equal(t, start, time.Now(), "no call waited for the semaphore")
			})
		})
	}
}
