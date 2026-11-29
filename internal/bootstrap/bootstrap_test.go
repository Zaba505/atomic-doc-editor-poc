package bootstrap_test

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/bootstrap"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func TestEnsureWorkingCopy_arguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*env, *bootstrap.FS, *bootstrap.Atomic)
	}{
		{"nil FS", func(_ *env, fsys *bootstrap.FS, _ *bootstrap.Atomic) { *fsys = nil }},
		{"nil Atomic", func(_ *env, _ *bootstrap.FS, a *bootstrap.Atomic) { *a = nil }},
		{"relative Dir", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.Dir = "a/b/wc" }},
		{"empty Dir", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.Dir = "" }},
		{"unclean Dir", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.Dir = e.root + "/a/../a/b/wc" }},
		{"trailing slash", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.Dir = e.dir + "/" }},
		{"empty View", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.View = "" }},
		{"zero Project", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.Project = repo.ProjectURL{} }},
		{"zero RequestTimeout", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.RequestTimeout = 0 }},
		{"negative RequestTimeout", func(e *env, _ *bootstrap.FS, _ *bootstrap.Atomic) { e.want.RequestTimeout = -time.Second }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			var fsys bootstrap.FS = e.fsys
			var a bootstrap.Atomic = e.atomic
			tc.change(e, &fsys, &a)

			out, err := bootstrap.EnsureWorkingCopy(t.Context(), fsys, a, e.want)
			require.Error(t, err)
			require.Empty(t, configNames(err))
			require.Zero(t, out)
			require.Empty(t, e.fsys.Calls())
			require.Empty(t, e.atomic.Clones())
			require.Empty(t, e.atomic.Opens())
		})
	}
}

func TestEnsureWorkingCopy_step1(t *testing.T) {
	t.Parallel()

	t.Run("missing Dir is cloned", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		out, err := e.run(t)
		require.NoError(t, err)

		parent := filepath.Join(e.root, "a", "b")
		require.True(t, e.exists(t, parent))
		require.Contains(t, e.fsys.Calls(), "MkdirAll "+parent)
		require.Equal(t, []repo.CloneRequest{{
			Project:        mustURL(t, projectURL),
			View:           "main",
			Parent:         parent,
			Dir:            e.dir,
			RequestTimeout: 30 * time.Second,
		}}, e.atomic.Clones())
		require.Equal(t, []string{e.dir}, e.atomic.Opens())

		require.True(t, out.Cloned)
		require.Equal(t, "main", out.View)
		require.Equal(t, e.repo.views, out.Views)
		require.Contains(t, out.Warnings, "couldn't check above "+filepath.Dir(e.root)+" for .git")
		requireRemoveAlls(t, e.fsys)
		requireNoCall(t, e.fsys, "Remove")
	})

	t.Run("the walk stats every ancestor inside the root", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, err := e.run(t)
		require.NoError(t, err)
		calls := e.fsys.Calls()
		for _, a := range []string{filepath.Join(e.root, "a", "b"), filepath.Join(e.root, "a"), e.root, filepath.Dir(e.root)} {
			require.Contains(t, calls, "Stat "+filepath.Join(a, ".git"))
		}
		// The walk stopped at the first error, outside the root.
		require.NotContains(t, calls, "Stat "+filepath.Join(filepath.Dir(filepath.Dir(e.root)), ".git"))
	})

	t.Run("empty Dir is removed, then cloned", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(e.dir, 0o755))
		out, err := e.run(t)
		require.NoError(t, err)
		require.True(t, out.Cloned)
		require.Contains(t, e.fsys.Calls(), "Remove "+e.dir)
		require.Len(t, e.atomic.Clones(), 1)
		require.Equal(t, []bool{false}, e.atomic.DirExisted(), "Dir must be removed before Clone runs")
		calls := e.fsys.Calls()
		require.Less(t, slices.Index(calls, "ReadDir "+e.dir), slices.Index(calls, "Remove "+e.dir))
		require.True(t, e.exists(t, filepath.Join(e.dir, ".atomic", "atomic.redb")))
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("Remove of an empty Dir failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(e.dir, 0o755))
		boom := errors.New("boom")
		e.fsys.removeErr = boom
		_, err := e.run(t)
		require.ErrorIs(t, err, boom)
		require.Empty(t, configNames(err))
		require.Empty(t, e.atomic.Clones())
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("Dir that is a file", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(filepath.Dir(e.dir), 0o755))
		require.NoError(t, e.files.WriteFile(e.dir, []byte("x"), 0o644))
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" exists and isn't a directory")
		require.Empty(t, e.atomic.Clones())
		require.True(t, e.exists(t, e.dir))
		requireRemoveAlls(t, e.fsys)
		requireNoCall(t, e.fsys, "Remove")
	})

	t.Run("valid existing clone", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		out, err := e.run(t)
		require.NoError(t, err)
		require.False(t, out.Cloned)
		require.Equal(t, "main", out.View)
		require.Zero(t, out.Views)
		require.Empty(t, out.Warnings)
		require.Empty(t, e.atomic.Clones())
		require.Equal(t, []string{e.dir}, e.atomic.Opens())
		requireNoCall(t, e.fsys, "MkdirAll")
		requireRemoveAlls(t, e.fsys)
		requireNoCall(t, e.fsys, "Remove")
	})

	t.Run("existing directory without atomic.redb", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(e.dir, 0o755))
		require.NoError(t, e.files.WriteFile(filepath.Join(e.dir, "notes.txt"), []byte("x"), 0o644))
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" exists but isn't an Atomic working copy; atomic clone needs a directory that doesn't exist")
		require.Empty(t, e.atomic.Clones())
		require.True(t, e.exists(t, filepath.Join(e.dir, "notes.txt")))
	})

	t.Run("atomic.redb that is a directory", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(filepath.Join(e.dir, ".atomic", "atomic.redb"), 0o755))
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" exists but isn't an Atomic working copy; atomic clone needs a directory that doesn't exist")
		require.Empty(t, e.atomic.Clones())
	})

	t.Run("a clone that leaves no atomic.redb", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.atomic.noRedb = true
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" exists but isn't an Atomic working copy; atomic clone needs a directory that doesn't exist")
	})

	t.Run("Stat failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		boom := errors.New("boom")
		e.fsys.statErr = map[string]error{e.dir: boom}
		_, err := e.run(t)
		require.ErrorIs(t, err, boom)
		require.Empty(t, configNames(err))
		require.Empty(t, e.atomic.Clones())
	})

	t.Run("ReadDir failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.NoError(t, e.files.MkdirAll(e.dir, 0o755))
		boom := errors.New("boom")
		e.fsys.readDirErr = boom
		_, err := e.run(t)
		require.ErrorIs(t, err, boom)
		require.Empty(t, configNames(err))
		require.True(t, e.exists(t, e.dir))
		require.Empty(t, e.atomic.Clones())
	})
}

func TestEnsureWorkingCopy_gitWalk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		make func(e *env, gitPath string) error
	}{
		{".git directory", func(e *env, p string) error { return e.files.MkdirAll(p, 0o755) }},
		{".git file", func(e *env, p string) error { return e.files.WriteFile(p, []byte("gitdir: x\n"), 0o644) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			ancestor := filepath.Join(e.root, "a")
			require.NoError(t, e.files.MkdirAll(ancestor, 0o755))
			require.NoError(t, tc.make(e, filepath.Join(ancestor, ".git")))

			_, err := e.run(t)
			requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" is inside a Git checkout at "+ancestor+"; Atomic binds the working copy's location to Git admin paths")
			require.Empty(t, e.atomic.Clones())
			requireNoCall(t, e.fsys, "MkdirAll")
			require.False(t, e.exists(t, filepath.Join(e.root, "a", "b")))
		})
	}
}

func TestEnsureWorkingCopy_cloneFailures(t *testing.T) {
	t.Parallel()

	repoErr := func(k repo.Kind) error {
		return &repo.Error{Op: "clone", Kind: k, Exit: 4}
	}

	for _, tc := range []struct {
		name   string
		err    error
		cancel bool
		msg    func(e *env) string
	}{
		{"Auth", repoErr(repo.Auth), false, func(*env) string {
			return "atomic.storage refused your identity. Run `atomic identity whoami`, then `atomic identity register https://atomic.storage`. The partial clone was removed."
		}},
		{"RemoteNotFound", repoErr(repo.RemoteNotFound), false, func(*env) string {
			return "project not found, or not visible to your identity (atomic.storage answers 404 for private projects). Check DOCEDIT_PROJECT_URL; register your identity. The partial clone was removed."
		}},
		{"Offline", repoErr(repo.Offline), false, func(*env) string {
			return "couldn't reach " + projectURL + "; check the network or proxy settings. The partial clone was removed."
		}},
		{"RemoteRejected", repoErr(repo.RemoteRejected), false, func(*env) string {
			return "clone failed (RemoteRejected); the partial clone was removed"
		}},
		{"Timeout", repoErr(repo.Timeout), false, func(e *env) string {
			return "clone cancelled; the partial clone at " + e.dir + " was removed"
		}},
		{"cancelled ctx", nil, true, func(e *env) string {
			return "clone cancelled; the partial clone at " + e.dir + " was removed"
		}},
		{"expired ctx", context.DeadlineExceeded, false, func(e *env) string {
			return "clone cancelled; the partial clone at " + e.dir + " was removed"
		}},
		{"not a *repo.Error", errors.New("exec: atomic: permission denied"), false, func(*env) string {
			return "clone failed (exec: atomic: permission denied); the partial clone was removed"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			ctx := t.Context()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				e.atomic.cloneResult = func(ctx context.Context) error {
					cancel()
					return ctx.Err()
				}
			} else {
				e.atomic.cloneErr = tc.err
			}

			out, err := bootstrap.EnsureWorkingCopy(ctx, e.fsys, e.atomic, e.want)
			requirePlainError(t, err, tc.msg(e))
			require.Zero(t, out)
			require.False(t, e.exists(t, e.dir))
			requireRemoveAlls(t, e.fsys, e.dir)
			require.Len(t, e.atomic.Clones(), 1)
			require.Empty(t, e.atomic.Opens())
			var re *repo.Error
			switch {
			case tc.cancel:
				require.ErrorIs(t, err, context.Canceled)
			case !errors.As(tc.err, &re):
				require.ErrorIs(t, err, tc.err)
			default:
				var got *repo.Error
				require.ErrorAs(t, err, &got)
				require.Same(t, tc.err, got)
			}
		})
	}

	t.Run("TargetExists", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		cloneErr := repoErr(repo.TargetExists)
		e.atomic.cloneErr = cloneErr
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" already exists; atomic clone needs a directory that doesn't exist")
		require.ErrorIs(t, err, cloneErr)
		require.True(t, e.exists(t, e.dir))
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("RemoveAll failing", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			kind repo.Kind
			msg  func(e *env) string
		}{
			{repo.Auth, func(e *env) string {
				return "atomic.storage refused your identity. Run `atomic identity whoami`, then `atomic identity register https://atomic.storage`. The partial clone at " + e.dir + " couldn't be removed; delete it before restarting."
			}},
			{repo.Timeout, func(e *env) string {
				return "clone cancelled; the partial clone at " + e.dir + " couldn't be removed; delete it before restarting"
			}},
			{repo.Internal, func(e *env) string {
				return "clone failed (Internal); the partial clone at " + e.dir + " couldn't be removed; delete it before restarting"
			}},
		} {
			t.Run(tc.kind.String(), func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				cloneErr := repoErr(tc.kind)
				rmErr := errors.New("permission denied")
				e.atomic.cloneErr = cloneErr
				e.fsys.removeAllErr = rmErr
				_, err := e.run(t)
				requirePlainError(t, err, tc.msg(e))
				require.ErrorIs(t, err, cloneErr)
				require.ErrorIs(t, err, rmErr)
				require.True(t, e.exists(t, e.dir))
			})
		}
	})

	t.Run("MkdirAll failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		// A file where the parent should be.
		require.NoError(t, e.files.MkdirAll(filepath.Join(e.root, "a"), 0o755))
		require.NoError(t, e.files.WriteFile(filepath.Join(e.root, "a", "b"), []byte("x"), 0o644))
		_, err := e.run(t)
		require.Error(t, err)
		require.Empty(t, configNames(err))
		require.Empty(t, e.atomic.Clones())
		requireRemoveAlls(t, e.fsys)
	})
}

func TestEnsureWorkingCopy_verification(t *testing.T) {
	t.Parallel()

	statusErr := func(k repo.Kind) error {
		return &repo.Error{Op: "status", Kind: k, Exit: 3}
	}

	for _, tc := range []struct {
		name    string
		kind    repo.Kind
		config  bool
		message func(e *env) string
	}{
		{"MovedWorkingCopy", repo.MovedWorkingCopy, false, func(*env) string {
			return "this working copy was moved or copied; Atomic binds a working copy to its path; clone again into a new directory"
		}},
		{"NotRepository", repo.NotRepository, true, func(e *env) string {
			return e.dir + " isn't an Atomic repository"
		}},
		{"Locked", repo.Locked, false, func(e *env) string {
			return "another atomic process is using " + e.dir
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.makeClone(t)
			want := statusErr(tc.kind)
			e.repo.statusErr = want
			_, err := e.run(t)
			if tc.config {
				requireConfigError(t, err, "DOCEDIT_WORKDIR", tc.message(e))
			} else {
				requirePlainError(t, err, tc.message(e))
			}
			require.ErrorIs(t, err, want)
			requireRemoveAlls(t, e.fsys)
		})
	}

	t.Run("other Status failure", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		want := statusErr(repo.Internal)
		e.repo.statusErr = want
		_, err := e.run(t)
		require.ErrorIs(t, err, want)
		require.Empty(t, configNames(err))
	})

	t.Run("Open failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		want := errors.New("no atomic")
		e.atomic.openErr = want
		_, err := e.run(t)
		require.ErrorIs(t, err, want)
		require.Empty(t, configNames(err))
		require.Empty(t, e.repo.Calls())
	})

	t.Run("repository root is Dir's parent", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		parent := filepath.Dir(e.dir)
		e.repo.status.RepositoryRoot = parent
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" is inside another Atomic repository rooted at "+parent)
	})

	t.Run("repository root that is Dir by another path", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		// Not the same string, but the same directory.
		e.repo.status.RepositoryRoot = filepath.Join(e.root, "a", "b", "..", "b", "wc")
		_, err := e.run(t)
		require.NoError(t, err)
	})

	t.Run("repository root that can't be stat'd", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		e.repo.status.RepositoryRoot = filepath.Join(e.root, "gone")
		_, err := e.run(t)
		require.ErrorIs(t, err, fs.ErrNotExist)
		require.Empty(t, configNames(err))
	})

	t.Run("no remotes", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		e.repo.remotes = nil
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" looks like an incomplete clone (no remote configured); delete it and restart")
	})

	t.Run("only an upstream remote", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		e.repo.remotes = []repo.Remote{{Name: "upstream", URL: mustURL(t, projectURL)}}
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_WORKDIR", e.dir+" has no remote named origin; the editor pushes to origin")
	})

	t.Run("origin for another project", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		e.repo.remotes = []repo.Remote{{Name: "origin", URL: mustURL(t, otherURL)}}
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_PROJECT_URL", e.dir+" is a clone of "+otherURL+", not "+projectURL)
	})

	t.Run("Remotes failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		want := errors.New("boom")
		e.repo.remotesErr = want
		_, err := e.run(t)
		require.ErrorIs(t, err, want)
		require.Empty(t, configNames(err))
	})

	t.Run("bare-form origin against the /code form", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		bare, err := repo.ParseRemoteURL("https://tenant.atomic.storage/workspaces/w/projects/p")
		require.NoError(t, err)
		e.repo.remotes = []repo.Remote{{Name: "upstream", URL: mustURL(t, otherURL)}, {Name: "origin", URL: bare}}
		out, err := e.run(t)
		require.NoError(t, err)
		require.False(t, out.Cloned)
	})
}

func TestEnsureWorkingCopy_emptyViews(t *testing.T) {
	t.Parallel()

	t.Run("created, absent from the remote", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("main", 0))
		e.repo.remoteViews = viewList(view("dev", 2), view("release", 5))
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_VIEW", "the remote has no view 'main'; available: dev, release; set DOCEDIT_VIEW")
		require.False(t, e.exists(t, e.dir))
		requireRemoveAlls(t, e.fsys, e.dir)
		require.Contains(t, e.repo.Calls(), "RemoteViews origin")
	})

	t.Run("created, not listed locally and absent from the remote", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("dev", 4))
		e.repo.remoteViews = viewList(view("dev", 4))
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_VIEW", "the remote has no view 'main'; available: dev; set DOCEDIT_VIEW")
		require.False(t, e.exists(t, e.dir))
	})

	t.Run("created, the remote lists no views", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("main", 0))
		e.repo.remoteViews = viewList()
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_VIEW", "the remote has no view 'main'; available: none; set DOCEDIT_VIEW")
		require.False(t, e.exists(t, e.dir))
	})

	t.Run("created, absent from the remote, RemoveAll failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("main", 0))
		e.repo.remoteViews = viewList(view("dev", 2))
		rmErr := errors.New("permission denied")
		e.fsys.removeAllErr = rmErr
		_, err := e.run(t)
		requireConfigError(t, err, "DOCEDIT_VIEW", "the remote has no view 'main'; available: dev; set DOCEDIT_VIEW; the clone at "+e.dir+" couldn't be removed; delete it before restarting")
		require.ErrorIs(t, err, rmErr)
	})

	t.Run("created, present on the remote", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("main", 0))
		e.repo.remoteViews = viewList(view("main", 0))
		out, err := e.run(t)
		require.NoError(t, err)
		require.True(t, out.Cloned)
		require.Equal(t, e.repo.views, out.Views)
		require.Equal(t, "view 'main' is empty on the remote too", out.Warnings[len(out.Warnings)-1])
		require.True(t, e.exists(t, e.dir))
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("created, RemoteViews failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.repo.views = viewList(view("main", 0))
		e.repo.remoteViewsErr = &repo.Error{Op: "view list", Kind: repo.Offline, Exit: 4}
		out, err := e.run(t)
		require.NoError(t, err)
		require.True(t, out.Cloned)
		require.Equal(t, []string{
			"couldn't check above " + filepath.Dir(e.root) + " for .git",
			"couldn't confirm that view 'main' exists on the remote; it is empty here",
		}, out.Warnings)
		require.True(t, e.exists(t, filepath.Join(e.dir, ".atomic", "atomic.redb")))
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("not created", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		e.repo.views = viewList(view("main", 0))
		out, err := e.run(t)
		require.NoError(t, err)
		require.False(t, out.Cloned)
		require.Zero(t, out.Views)
		require.Equal(t, []string{"current view main has no changes"}, out.Warnings)
		require.NotContains(t, e.repo.Calls(), "RemoteViews origin")
	})

	t.Run("Views failing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.makeClone(t)
		want := errors.New("boom")
		e.repo.viewsErr = want
		_, err := e.run(t)
		require.ErrorIs(t, err, want)
		require.Empty(t, configNames(err))
		requireRemoveAlls(t, e.fsys)
	})

	t.Run("a failed check on an existing directory leaves it in place", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			spoil func(t *testing.T, e *env)
		}{
			{"Status", func(_ *testing.T, e *env) { e.repo.statusErr = &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3} }},
			{"root", func(_ *testing.T, e *env) { e.repo.status.RepositoryRoot = filepath.Dir(e.dir) }},
			{"no remotes", func(_ *testing.T, e *env) { e.repo.remotes = nil }},
			{"other project", func(t *testing.T, e *env) {
				e.repo.remotes = []repo.Remote{{Name: "origin", URL: mustURL(t, otherURL)}}
			}},
			{"Views", func(_ *testing.T, e *env) { e.repo.viewsErr = errors.New("boom") }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.makeClone(t)
				tc.spoil(t, e)
				_, err := e.run(t)
				require.Error(t, err)
				require.True(t, e.exists(t, filepath.Join(e.dir, "doc.md")))
				require.True(t, e.exists(t, filepath.Join(e.dir, ".atomic", "atomic.redb")))
				requireRemoveAlls(t, e.fsys)
				requireNoCall(t, e.fsys, "Remove")
				require.NotContains(t, e.repo.Calls(), "RemoteViews origin")
			})
		}
	})
}

func TestEnsureWorkingCopy_warningsInOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.repo.views = viewList(view("main", 0))
	e.repo.remoteViews = viewList(view("main", 0))
	out, err := e.run(t)
	require.NoError(t, err)
	require.Equal(t, bootstrap.Outcome{
		Cloned: true,
		View:   "main",
		Views:  viewList(view("main", 0)),
		Warnings: []string{
			"couldn't check above " + filepath.Dir(e.root) + " for .git",
			"view 'main' is empty on the remote too",
		},
	}, out)
}
