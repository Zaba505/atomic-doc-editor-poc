package bootstrap_test

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/bedrock/host/hosttest"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/bootstrap"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// testFS is the bootstrap.FS the tests pass in. It holds the hosttest
// filesystem in a named field, records every call, and fails the calls a
// case asks it to.
type testFS struct {
	files *hosttest.Filesystem

	mu           sync.Mutex
	calls        []string
	statErr      map[string]error // by name
	readDirErr   error
	removeErr    error
	removeAllErr error
}

var _ bootstrap.FS = (*testFS)(nil)

func (f *testFS) record(op, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+name)
}

func (f *testFS) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *testFS) Stat(name string) (fs.FileInfo, error) {
	f.record("Stat", name)
	f.mu.Lock()
	err := f.statErr[name]
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.files.Stat(name)
}

func (f *testFS) ReadDir(name string) ([]fs.DirEntry, error) {
	f.record("ReadDir", name)
	f.mu.Lock()
	err := f.readDirErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.files.ReadDir(name)
}

func (f *testFS) MkdirAll(name string, perm fs.FileMode) error {
	f.record("MkdirAll", name)
	return f.files.MkdirAll(name, perm)
}

func (f *testFS) Remove(name string) error {
	f.record("Remove", name)
	f.mu.Lock()
	err := f.removeErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.files.Remove(name)
}

func (f *testFS) RemoveAll(name string) error {
	f.record("RemoveAll", name)
	f.mu.Lock()
	err := f.removeAllErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.files.RemoveAll(name)
}

// fakeAtomic is the bootstrap.Atomic the tests pass in. Its Clone creates
// <Dir>/.atomic/atomic.redb through the hosttest filesystem, unless noRedb is
// set, then returns cloneErr, or what cloneResult returns when it is set.
type fakeAtomic struct {
	files *hosttest.Filesystem
	repo  *fakeRepo

	noRedb      bool
	cloneErr    error
	cloneResult func(ctx context.Context) error
	openErr     error

	mu         sync.Mutex
	clones     []repo.CloneRequest
	dirExisted []bool // per Clone call: whether req.Dir existed when it was called
	opens      []string
}

var _ bootstrap.Atomic = (*fakeAtomic)(nil)

func (a *fakeAtomic) Clone(ctx context.Context, req repo.CloneRequest) error {
	_, statErr := a.files.Stat(req.Dir)
	a.mu.Lock()
	a.clones = append(a.clones, req)
	a.dirExisted = append(a.dirExisted, statErr == nil)
	a.mu.Unlock()
	if err := a.files.MkdirAll(filepath.Join(req.Dir, ".atomic"), 0o755); err != nil {
		return err
	}
	if !a.noRedb {
		if err := a.files.WriteFile(filepath.Join(req.Dir, ".atomic", "atomic.redb"), []byte("db"), 0o644); err != nil {
			return err
		}
	}
	if a.cloneResult != nil {
		return a.cloneResult(ctx)
	}
	return a.cloneErr
}

func (a *fakeAtomic) Open(dir string) (bootstrap.Repo, error) {
	a.mu.Lock()
	a.opens = append(a.opens, dir)
	a.mu.Unlock()
	if a.openErr != nil {
		return nil, a.openErr
	}
	return a.repo, nil
}

func (a *fakeAtomic) Clones() []repo.CloneRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.clones)
}

func (a *fakeAtomic) DirExisted() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.dirExisted)
}

func (a *fakeAtomic) Opens() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.opens)
}

// fakeRepo is the bootstrap.Repo a fakeAtomic opens. It returns scripted
// values and records its calls.
type fakeRepo struct {
	status         repo.Status
	statusErr      error
	views          repo.ViewList
	viewsErr       error
	remoteViews    repo.ViewList
	remoteViewsErr error
	remotes        []repo.Remote
	remotesErr     error

	mu    sync.Mutex
	calls []string
}

var _ bootstrap.Repo = (*fakeRepo)(nil)

func (r *fakeRepo) record(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *fakeRepo) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *fakeRepo) Status(context.Context) (repo.Status, error) {
	r.record("Status")
	return r.status, r.statusErr
}

func (r *fakeRepo) Views(context.Context) (repo.ViewList, error) {
	r.record("Views")
	return r.views, r.viewsErr
}

func (r *fakeRepo) RemoteViews(_ context.Context, remote string) (repo.ViewList, error) {
	r.record("RemoteViews " + remote)
	return r.remoteViews, r.remoteViewsErr
}

func (r *fakeRepo) Remotes(context.Context) ([]repo.Remote, error) {
	r.record("Remotes")
	return r.remotes, r.remotesErr
}

const (
	projectURL = "https://tenant.atomic.storage/workspaces/w/projects/p/code"
	otherURL   = "https://tenant.atomic.storage/workspaces/w/projects/other/code"
)

// env is one case's filesystem, fakes and Want.
type env struct {
	root   string // the hosttest directory
	dir    string // <root>/a/b/wc
	files  *hosttest.Filesystem
	fsys   *testFS
	atomic *fakeAtomic
	repo   *fakeRepo
	want   bootstrap.Want
}

// newEnv returns a case whose Dir, <root>/a/b/wc, is missing, and whose
// fakes describe a healthy clone of projectURL on view "main".
func newEnv(t *testing.T) *env {
	t.Helper()
	files := hosttest.New(t).Filesystem()
	root, err := files.Getwd()
	require.NoError(t, err)
	dir := filepath.Join(root, "a", "b", "wc")
	project := mustURL(t, projectURL)
	r := &fakeRepo{
		status:      repo.Status{SchemaVersion: 1, RepositoryRoot: dir, View: "main"},
		views:       viewList(view("main", 3), view("dev", 0)),
		remoteViews: viewList(view("main", 3)),
		remotes:     []repo.Remote{{Name: "origin", URL: project, Default: true}},
	}
	return &env{
		root:   root,
		dir:    dir,
		files:  files,
		fsys:   &testFS{files: files},
		atomic: &fakeAtomic{files: files, repo: r},
		repo:   r,
		want: bootstrap.Want{
			Project:        project,
			Dir:            dir,
			View:           "main",
			RequestTimeout: 30 * time.Second,
		},
	}
}

func (e *env) run(t *testing.T) (bootstrap.Outcome, error) {
	t.Helper()
	return bootstrap.EnsureWorkingCopy(t.Context(), e.fsys, e.atomic, e.want)
}

// makeClone makes Dir an existing working copy, with a file beside the
// database, without going through Clone.
func (e *env) makeClone(t *testing.T) {
	t.Helper()
	require.NoError(t, e.files.MkdirAll(filepath.Join(e.dir, ".atomic"), 0o755))
	require.NoError(t, e.files.WriteFile(filepath.Join(e.dir, ".atomic", "atomic.redb"), []byte("db"), 0o644))
	require.NoError(t, e.files.WriteFile(filepath.Join(e.dir, "doc.md"), []byte("# doc\n"), 0o644))
}

func (e *env) exists(t *testing.T, name string) bool {
	t.Helper()
	_, err := e.files.Stat(name)
	if err == nil {
		return true
	}
	require.ErrorIs(t, err, fs.ErrNotExist)
	return false
}

func mustURL(t *testing.T, s string) repo.ProjectURL {
	t.Helper()
	u, err := repo.ParseProjectURL(s)
	require.NoError(t, err)
	return u
}

func view(name string, changes int) repo.View {
	return repo.View{Name: name, Scope: "shared", ChangeCount: changes}
}

func viewList(views ...repo.View) repo.ViewList {
	return repo.ViewList{SchemaVersion: 1, Source: "local", Views: views}
}

// configNames collects the Name of every *config.Error in err's tree,
// walking both Unwrap() error and Unwrap() []error.
func configNames(err error) []string {
	var names []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if ce, ok := e.(*config.Error); ok {
			names = append(names, ce.Name)
		}
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return names
}

// requireConfigError requires err to be a *config.Error naming setting, and
// no other *config.Error, whose cause's text is msg.
func requireConfigError(t *testing.T, err error, setting, msg string) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, []string{setting}, configNames(err), "error: %v", err)
	ce, ok := err.(*config.Error)
	require.True(t, ok, "error %T is not a *config.Error", err)
	require.EqualError(t, ce.Err, msg)
}

// requirePlainError requires err to have the text msg and no
// *config.Error anywhere in its chain.
func requirePlainError(t *testing.T, err error, msg string) {
	t.Helper()
	require.EqualError(t, err, msg)
	require.Empty(t, configNames(err), "error: %v", err)
}

// requireRemoveAlls requires the RemoveAll calls the FS saw to be want.
func requireRemoveAlls(t *testing.T, fsys *testFS, want ...string) {
	t.Helper()
	var got []string
	for _, c := range fsys.Calls() {
		if name, ok := cutOp(c, "RemoveAll"); ok {
			got = append(got, name)
		}
	}
	require.Equal(t, want, got)
}

// requireNoCall requires that the FS saw no call of op.
func requireNoCall(t *testing.T, fsys *testFS, op string) {
	t.Helper()
	for _, c := range fsys.Calls() {
		_, ok := cutOp(c, op)
		require.False(t, ok, "unexpected call %q", c)
	}
}

func cutOp(call, op string) (string, bool) {
	if len(call) > len(op) && call[:len(op)+1] == op+" " {
		return call[len(op)+1:], true
	}
	return "", false
}
