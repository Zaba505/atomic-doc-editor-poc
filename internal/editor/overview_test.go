package editor_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func ptr[T any](v T) *T { return &v }

// view is a view named name with the given parent, state and change count.
// An empty parent or state is nil.
func view(name, parent, state string, count int) repo.View {
	v := repo.View{Name: name, Scope: "draft", ChangeCount: count}
	if parent != "" {
		v.Parent = ptr(parent)
	}
	if state != "" {
		v.State = ptr(state)
	}
	return v
}

func viewList(current string, views ...repo.View) repo.ViewList {
	l := repo.ViewList{SchemaVersion: 1, Source: "local", Views: views}
	if current != "" {
		l.CurrentView = ptr(current)
	}
	return l
}

// overview runs s.Overview, failing the test on an error.
func overview(t *testing.T, s *editor.Service, allViews bool) editor.Overview {
	t.Helper()
	o, err := s.Overview(context.Background(), allViews)
	require.NoError(t, err)
	return o
}

// infoByName returns the ViewInfo named name in views, failing without one.
func infoByName(t *testing.T, views []editor.ViewInfo, name string) editor.ViewInfo {
	t.Helper()
	for _, v := range views {
		if v.Name == name {
			return v
		}
	}
	require.FailNow(t, "no view named "+name)
	return editor.ViewInfo{}
}

func viewNames(views []editor.ViewInfo) []string {
	var out []string
	for _, v := range views {
		out = append(out, v.Name)
	}
	return out
}

func TestPushStateString(t *testing.T) {
	t.Parallel()
	all := []editor.PushState{editor.PushStateUnknown, editor.PushStatePushed, editor.PushStateUnpushed, editor.PushStateLocalOnly}
	seen := map[string]bool{}
	for _, p := range all {
		s := p.String()
		require.NotEmpty(t, s)
		require.False(t, seen[s], "%q is not unique", s)
		seen[s] = true
	}
	require.Equal(t, "PushState(0)", editor.PushState(0).String())
}

func TestPushState(t *testing.T) {
	t.Parallel()
	cloned := viewList("dev", view("dev", "", "STATE1", 3), view("other", "", "OTHER", 1))

	cases := []struct {
		desc  string
		dev   repo.View
		push  editor.PushState
		count int
	}{
		{"same state", view("dev", "", "STATE1", 3), editor.PushStatePushed, 0},
		{"new state, more changes", view("dev", "", "STATE2", 5), editor.PushStateUnpushed, 2},
		{"new state, same count", view("dev", "", "STATE2", 3), editor.PushStateUnpushed, 0},
		{"new state, fewer changes", view("dev", "", "STATE2", 1), editor.PushStateUnpushed, 0},
		{"state now nil", view("dev", "", "", 3), editor.PushStateUnpushed, 0},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{
				statuses: []statusResult{{st: status("dev")}},
				views:    viewList("dev", tc.dev, view("other", "", "OTHER", 1)),
			}
			c := config(r, &fakeFiles{})
			c.Cloned = &cloned
			s := newService(t, c)
			require.Empty(t, r.Calls(), "New makes no Repo call")

			o := overview(t, s, false)

			dev := infoByName(t, o.Views, "dev")
			require.Equal(t, tc.push, dev.Push)
			require.Equal(t, tc.count, dev.Unpushed)
			other := infoByName(t, o.Views, "other")
			require.Equal(t, editor.PushStateUnknown, other.Push, "a view outside dev's chain has no baseline")
			require.Zero(t, other.Unpushed)
		})
	}

	t.Run("the clone's whole chain is seeded", func(t *testing.T) {
		t.Parallel()
		cl := viewList("feature", view("dev", "", "S1", 2), view("feature", "dev", "S2", 4))
		r := &fakeRepo{
			statuses: []statusResult{{st: status("feature")}},
			views:    viewList("feature", view("dev", "", "S1", 2), view("feature", "dev", "S3", 7)),
		}
		c := config(r, &fakeFiles{})
		c.Cloned = &cl
		s := newService(t, c)

		o := overview(t, s, false)

		require.Equal(t, editor.PushStatePushed, infoByName(t, o.Views, "dev").Push)
		f := infoByName(t, o.Views, "feature")
		require.Equal(t, editor.PushStateUnpushed, f.Push)
		require.Equal(t, 3, f.Unpushed)
	})

	t.Run("without Cloned every view is Unknown", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev")}},
			views:    viewList("dev", view("dev", "", "STATE1", 3), view("other", "", "OTHER", 1)),
		}
		s := newService(t, config(r, &fakeFiles{}))

		o := overview(t, s, false)

		for _, v := range o.Views {
			require.Equal(t, editor.PushStateUnknown, v.Push, v.Name)
			require.Zero(t, v.Unpushed, v.Name)
		}
	})

	t.Run("a Cloned without a current view seeds nothing", func(t *testing.T) {
		t.Parallel()
		cl := viewList("", view("dev", "", "STATE1", 3))
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev")}},
			views:    viewList("dev", view("dev", "", "STATE1", 3)),
		}
		c := config(r, &fakeFiles{})
		c.Cloned = &cl
		s := newService(t, c)

		require.Equal(t, editor.PushStateUnknown, infoByName(t, overview(t, s, false).Views, "dev").Push)
	})

	t.Run("local-only, then baselined", func(t *testing.T) {
		t.Parallel()
		list := viewList("dev", view("dev", "", "STATE1", 3), view("feature", "dev", "F1", 4))
		r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}, views: list}
		s := newService(t, config(r, &fakeFiles{}))

		s.MarkLocalOnly("feature")
		o := overview(t, s, false)
		require.Equal(t, editor.PushStateLocalOnly, infoByName(t, o.Views, "feature").Push)
		require.Equal(t, editor.PushStateUnknown, infoByName(t, o.Views, "dev").Push)

		s.SetBaselines(list, []string{"dev", "feature", "missing"})
		o = overview(t, s, false)
		require.Equal(t, editor.PushStatePushed, infoByName(t, o.Views, "dev").Push)
		require.Equal(t, editor.PushStatePushed, infoByName(t, o.Views, "feature").Push, "feature is no longer local-only")
	})
}

func TestOverviewViews(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, current string, list repo.ViewList, allViews bool) editor.Overview {
		t.Helper()
		r := &fakeRepo{statuses: []statusResult{{st: status(current)}}, views: list}
		f := &fakeFiles{}
		o := overview(t, newService(t, config(r, f)), allViews)
		require.Empty(t, f.Ops(), "Overview never touches the files")
		return o
	}

	t.Run("stashes and the scaffold park are hidden by default", func(t *testing.T) {
		t.Parallel()
		list := viewList("dev", view("atomic-clone-scaffold-park", "", "", 0), view("dev", "", "S", 1), view("stash/1", "dev", "", 0), view("stashed", "", "", 0))

		o := run(t, "dev", list, false)
		require.Equal(t, []string{"dev", "stashed"}, viewNames(o.Views))
		require.False(t, o.AllViews)

		o = run(t, "dev", list, true)
		require.Equal(t, []string{"atomic-clone-scaffold-park", "dev", "stash/1", "stashed"}, viewNames(o.Views))
		require.True(t, o.AllViews)
	})

	t.Run("a current stash is shown", func(t *testing.T) {
		t.Parallel()
		list := viewList("stash/1", view("dev", "", "S", 1), view("stash/1", "dev", "", 0), view("stash/2", "dev", "", 0))
		o := run(t, "stash/1", list, false)
		require.Equal(t, []string{"dev", "stash/1"}, viewNames(o.Views))
		require.True(t, infoByName(t, o.Views, "stash/1").Current)
	})

	t.Run("view fields", func(t *testing.T) {
		t.Parallel()
		shared := view("dev", "", "S", 5)
		shared.Scope = "shared"
		list := viewList("feature", shared, view("feature", "dev", "F", 7))
		o := run(t, "feature", list, false)
		require.Equal(t, "feature", o.Current)
		require.Equal(t, []editor.ViewInfo{
			{Name: "dev", Scope: "shared", Parent: "", Current: false, ChangeCount: 5, Push: editor.PushStateUnknown},
			{Name: "feature", Scope: "draft", Parent: "dev", Current: true, ChangeCount: 7, Push: editor.PushStateUnknown},
		}, o.Views)
	})

	t.Run("the chain runs root first", func(t *testing.T) {
		t.Parallel()
		list := viewList("sub", view("dev", "", "", 1), view("feature", "dev", "", 2), view("other", "", "", 0), view("sub", "feature", "", 3))
		o := run(t, "sub", list, false)
		require.Equal(t, []string{"dev", "feature", "sub"}, viewNames(o.Chain))
		require.True(t, o.Chain[2].Current)
	})

	t.Run("a missing parent ends the chain", func(t *testing.T) {
		t.Parallel()
		list := viewList("sub", view("feature", "gone", "", 2), view("sub", "feature", "", 3))
		o := run(t, "sub", list, false)
		require.Equal(t, []string{"feature", "sub"}, viewNames(o.Chain))
	})

	t.Run("a cycle ends", func(t *testing.T) {
		t.Parallel()
		list := viewList("a", view("a", "b", "", 1), view("b", "a", "", 1))
		o := run(t, "a", list, false)
		require.Equal(t, []string{"b", "a"}, viewNames(o.Chain))
	})

	t.Run("an unlisted current view has no chain", func(t *testing.T) {
		t.Parallel()
		o := run(t, "ghost", viewList("dev", view("dev", "", "", 1)), false)
		require.Empty(t, o.Chain)
		require.Equal(t, "ghost", o.Current)
	})

	t.Run("NeedsReindex comes from Status", func(t *testing.T) {
		t.Parallel()
		for _, want := range []bool{false, true} {
			st := status("dev")
			st.NeedsReindex = want
			r := &fakeRepo{statuses: []statusResult{{st: st}}, views: viewList("dev", view("dev", "", "", 1))}
			o := overview(t, newService(t, config(r, &fakeFiles{})), false)
			require.Equal(t, want, o.NeedsReindex)
		}
	})
}

// authorsMethods returns the four Service methods that report the authors of
// the last change recorded in this run, each against a service on feature
// with origin configured.
func authorsMethods() map[string]func(t *testing.T, s *editor.Service) []repo.Author {
	return map[string]func(t *testing.T, s *editor.Service) []repo.Author{
		"Overview": func(t *testing.T, s *editor.Service) []repo.Author {
			o, err := s.Overview(t.Context(), false)
			require.NoError(t, err)
			return o.Authors
		},
		"Changes": func(t *testing.T, s *editor.Service) []repo.Author {
			c, err := s.Changes(t.Context())
			require.NoError(t, err)
			return c.Authors
		},
		"PushPlan": func(t *testing.T, s *editor.Service) []repo.Author {
			plan, err := s.PushPlan(t.Context())
			require.NoError(t, err)
			return plan.Authors
		},
		"Push": func(t *testing.T, s *editor.Service) []repo.Author {
			pushed, err := s.Push(t.Context(), editor.PushRequest{View: "feature"})
			require.NoError(t, err)
			return pushed.Authors
		},
	}
}

// authorsService is a service on feature, with a.md modified on disk, and
// origin configured, whose Record answers onRecord.
func authorsService(t *testing.T, onRecord func(context.Context, repo.RecordRequest) (repo.Change, error)) *editor.Service {
	t.Helper()
	r := pushRepo(t, entry("a.md", "modified", "M"))
	r.onRecord = onRecord
	return newService(t, config(r, onDisk(t, map[string]string{"a.md": "text\n"})))
}

// recordA records a.md on feature through s.
func recordA(t *testing.T, s *editor.Service) (editor.Recorded, error) {
	t.Helper()
	return s.Record(t.Context(), editor.RecordRequest{View: "feature", Message: "m", Paths: paths(t, "a.md")})
}

// TestLastAuthors is sidecar design §4.6: the editor never sees an identity,
// so it names the authors of the last change it recorded in this run, and
// nothing before the first record.
func TestLastAuthors(t *testing.T) {
	t.Parallel()
	bob := repo.Author{Name: "bob", Email: "bob@example.com"}

	for method, read := range authorsMethods() {
		t.Run(method+" reports nothing before the first record", func(t *testing.T) {
			t.Parallel()
			s := authorsService(t, hashed("H"))
			require.Nil(t, read(t, s))
		})

		t.Run(method+" reports the recorded change's author", func(t *testing.T) {
			t.Parallel()
			s := authorsService(t, hashed("H"))
			rec, err := recordA(t, s)
			require.NoError(t, err)
			require.Equal(t, []repo.Author{alice}, rec.Authors)
			require.Equal(t, []repo.Author{alice}, read(t, s))
		})

		t.Run(method+" reports every author of a change with two", func(t *testing.T) {
			t.Parallel()
			s := authorsService(t, func(_ context.Context, req repo.RecordRequest) (repo.Change, error) {
				return repo.Change{Hash: "H", Message: req.Message, Authors: []repo.Author{alice, bob}}, nil
			})
			rec, err := recordA(t, s)
			require.NoError(t, err)
			require.Equal(t, []repo.Author{alice, bob}, rec.Authors)
			require.Equal(t, []repo.Author{alice, bob}, read(t, s))
		})

		t.Run(method+" reports the latest record's authors", func(t *testing.T) {
			t.Parallel()
			n := 0
			s := authorsService(t, func(_ context.Context, req repo.RecordRequest) (repo.Change, error) {
				n++
				if n == 1 {
					return repo.Change{Hash: "H1", Authors: []repo.Author{alice}}, nil
				}
				return repo.Change{Hash: "H2", Authors: []repo.Author{bob}}, nil
			})
			_, err := recordA(t, s)
			require.NoError(t, err)
			_, err = recordA(t, s)
			require.NoError(t, err)
			require.Equal(t, []repo.Author{bob}, read(t, s))
		})

		t.Run(method+" is unchanged by a failed record", func(t *testing.T) {
			t.Parallel()
			fail := false
			s := authorsService(t, func(_ context.Context, req repo.RecordRequest) (repo.Change, error) {
				if fail {
					return repo.Change{Hash: "H2", Authors: []repo.Author{bob}}, &repo.Error{Op: "record", Kind: repo.Internal, Exit: 1}
				}
				return repo.Change{Hash: "H1", Authors: []repo.Author{alice}}, nil
			})
			_, err := recordA(t, s)
			require.NoError(t, err)

			fail = true
			_, err = recordA(t, s)
			require.Error(t, err)
			require.Equal(t, []repo.Author{alice}, read(t, s))
		})

		t.Run(method+" before the first record is unchanged by a failed record", func(t *testing.T) {
			t.Parallel()
			s := authorsService(t, func(context.Context, repo.RecordRequest) (repo.Change, error) {
				return repo.Change{}, &repo.Error{Op: "record", Kind: repo.NothingToRecord, Exit: 1}
			})
			_, err := recordA(t, s)
			require.Error(t, err)
			require.Nil(t, read(t, s))
		})
	}

	t.Run("a refused record changes nothing remembered", func(t *testing.T) {
		t.Parallel()
		s := authorsService(t, hashed("H"))
		_, err := recordA(t, s)
		require.NoError(t, err)
		_, err = s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		require.Equal(t, editor.ViewChanged, asRefusal(t, err).Reason)
		plan, err := s.PushPlan(t.Context())
		require.NoError(t, err)
		require.Equal(t, []repo.Author{alice}, plan.Authors)
	})

	t.Run("what a caller gets back can't change what is remembered", func(t *testing.T) {
		t.Parallel()
		s := authorsService(t, hashed("H"))
		rec, err := recordA(t, s)
		require.NoError(t, err)
		rec.Authors[0].Name = "mallory"
		plan, err := s.PushPlan(t.Context())
		require.NoError(t, err)
		plan.Authors[0].Name = "mallory"
		c, err := s.Changes(t.Context())
		require.NoError(t, err)
		require.Equal(t, []repo.Author{alice}, c.Authors)
	})
}

func TestOverviewContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}, views: viewList("dev", view("dev", "", "", 1))}
		c := config(r, &fakeFiles{})
		s := newService(t, c)

		_, err := s.Overview(t.Context(), false)
		require.NoError(t, err)

		require.Equal(t, []string{"Status", "Views"}, r.Ops())
		for _, call := range r.Calls() {
			require.True(t, call.HasDeadline, call.Op)
			require.Equal(t, start.Add(c.RPCTimeout), call.Deadline, call.Op)
			require.NoError(t, call.Err, call.Op)
		}
	})
}

func TestOverviewViewsError(t *testing.T) {
	t.Parallel()
	atomicErr := &repo.Error{Op: "view list", Kind: repo.Locked, Exit: 3}
	r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}, viewsErr: atomicErr}

	_, err := newService(t, config(r, &fakeFiles{})).Overview(context.Background(), false)

	ref := asRefusal(t, err)
	require.Equal(t, editor.Locked, ref.Reason)
	require.Same(t, atomicErr, ref.Atomic)
}

func TestOverviewStatusFails(t *testing.T) {
	t.Parallel()
	locked := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}
	r := &fakeRepo{statuses: []statusResult{{err: locked}}, views: viewList("dev", view("dev", "", "", 1))}

	_, err := newService(t, config(r, &fakeFiles{})).Overview(context.Background(), false)

	ref := asRefusal(t, err)
	require.Equal(t, editor.Locked, ref.Reason)
	require.Equal(t, []string{"Status"}, r.Ops(), "nothing runs after a failed Status")

	boom := errors.New("boom")
	r = &fakeRepo{statuses: []statusResult{{err: boom}}}
	_, err = newService(t, config(r, &fakeFiles{})).Overview(context.Background(), false)
	require.ErrorIs(t, err, boom)
	var other *editor.Refusal
	require.False(t, errors.As(err, &other))
}
