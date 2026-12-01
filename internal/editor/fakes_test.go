package editor_test

import (
	"context"
	"io/fs"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// call is one call a fake received: the operation, its argument, and what
// its context looked like while the call ran.
type call struct {
	Op          string
	Arg         string
	Deadline    time.Time
	HasDeadline bool
	Err         error // ctx.Err() as the call returned
}

// inflight counts the fake calls running at once, across every fake that
// shares it, and remembers the most it saw.
type inflight struct {
	mu       sync.Mutex
	now, max int
}

func (n *inflight) enter() {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.now++
	n.max = max(n.max, n.now)
	n.mu.Unlock()
	// Let any other goroutine that is wrongly running at the same time get
	// as far as entering a fake too.
	runtime.Gosched()
}

func (n *inflight) exit() {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.now--
	n.mu.Unlock()
}

func (n *inflight) Max() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.max
}

// statusResult is one answer of fakeRepo.Status.
type statusResult struct {
	st  repo.Status
	err error
}

// fakeRepo is an in-memory editor.Repo. Status answers from statuses in
// order and repeats the last one; Tracked answers from tracked; Views answers
// views and viewsErr; Whoami answers whoami and whoamiErr; IdentityByName
// answers byName and byNameErr, whatever name it is given. onStatus, when
// set, runs inside each Status call with its context and 0-based index, and
// onRecord, when set, answers each Record call; onSwitch and onCreate, when
// set, answer each SwitchView and CreateView call, which otherwise succeed.
// Remotes answers remotes and remotesErr; onPush, when set, answers each Push
// call, which otherwise succeeds with a zero result.
type fakeRepo struct {
	flight *inflight

	mu         sync.Mutex
	statuses   []statusResult
	tracked    map[string]bool
	trackedErr error
	views      repo.ViewList
	viewsErr   error
	whoami     repo.Identity
	whoamiErr  error
	byName     repo.Identity
	byNameErr  error
	onStatus   func(ctx context.Context, n int)
	onRecord   func(ctx context.Context, req repo.RecordRequest) (repo.Change, error)
	onSwitch   func(ctx context.Context, name string) error
	onCreate   func(ctx context.Context, name, from string) error
	remotes    []repo.Remote
	remotesErr error
	onPush     func(ctx context.Context, req repo.PushRequest) (repo.PushResult, error)
	pushes     []repo.PushRequest
	records    []repo.RecordRequest
	calls      []call
	nStatus    int
}

var _ editor.Repo = (*fakeRepo)(nil)

func (r *fakeRepo) record(ctx context.Context, op, arg string) {
	d, ok := ctx.Deadline()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call{Op: op, Arg: arg, Deadline: d, HasDeadline: ok, Err: ctx.Err()})
}

func (r *fakeRepo) Calls() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *fakeRepo) Ops() []string {
	var ops []string
	for _, c := range r.Calls() {
		ops = append(ops, c.Op)
	}
	return ops
}

func (r *fakeRepo) Status(ctx context.Context) (repo.Status, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.mu.Lock()
	n := r.nStatus
	r.nStatus++
	hook := r.onStatus
	var res statusResult
	if len(r.statuses) > 0 {
		res = r.statuses[min(n, len(r.statuses)-1)]
	}
	r.mu.Unlock()
	if hook != nil {
		hook(ctx, n)
	}
	r.record(ctx, "Status", "")
	return res.st, res.err
}

func (r *fakeRepo) Tracked(ctx context.Context, path string) (bool, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.record(ctx, "Tracked", path)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tracked[path], r.trackedErr
}

func (r *fakeRepo) Views(ctx context.Context) (repo.ViewList, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.record(ctx, "Views", "")
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.views, r.viewsErr
}

func (r *fakeRepo) Whoami(ctx context.Context) (repo.Identity, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.record(ctx, "Whoami", "")
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.whoami, r.whoamiErr
}

func (r *fakeRepo) IdentityByName(ctx context.Context, name string) (repo.Identity, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.record(ctx, "IdentityByName", name)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byName, r.byNameErr
}

// Record keeps req and answers onRecord, or an empty change when it is nil.
func (r *fakeRepo) Record(ctx context.Context, req repo.RecordRequest) (repo.Change, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.mu.Lock()
	r.records = append(r.records, repo.RecordRequest{Identity: req.Identity, Message: req.Message, Paths: slices.Clone(req.Paths), Expected: req.Expected})
	hook := r.onRecord
	r.mu.Unlock()
	var (
		change repo.Change
		err    error
	)
	if hook != nil {
		change, err = hook(ctx, req)
	}
	r.record(ctx, "Record", strings.Join(req.Paths, ","))
	return change, err
}

// SwitchView answers onSwitch, or nil when it is nil.
func (r *fakeRepo) SwitchView(ctx context.Context, name string) error {
	r.flight.enter()
	defer r.flight.exit()
	r.mu.Lock()
	hook := r.onSwitch
	r.mu.Unlock()
	var err error
	if hook != nil {
		err = hook(ctx, name)
	}
	r.record(ctx, "SwitchView", name)
	return err
}

// CreateView answers onCreate, or nil when it is nil. Its call's Arg is
// "<name> from <from>".
func (r *fakeRepo) CreateView(ctx context.Context, name, from string) error {
	r.flight.enter()
	defer r.flight.exit()
	r.mu.Lock()
	hook := r.onCreate
	r.mu.Unlock()
	var err error
	if hook != nil {
		err = hook(ctx, name, from)
	}
	r.record(ctx, "CreateView", name+" from "+from)
	return err
}

// Remotes answers remotes and remotesErr.
func (r *fakeRepo) Remotes(ctx context.Context) ([]repo.Remote, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.record(ctx, "Remotes", "")
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.remotes), r.remotesErr
}

// Push keeps req and answers onPush, or a zero result when it is nil. Its
// call's Arg is req.View.
func (r *fakeRepo) Push(ctx context.Context, req repo.PushRequest) (repo.PushResult, error) {
	r.flight.enter()
	defer r.flight.exit()
	r.mu.Lock()
	r.pushes = append(r.pushes, req)
	hook := r.onPush
	r.mu.Unlock()
	var (
		res repo.PushResult
		err error
	)
	if hook != nil {
		res, err = hook(ctx, req)
	}
	r.record(ctx, "Push", req.View)
	return res, err
}

// Pushes returns every request Push received, in order.
func (r *fakeRepo) Pushes() []repo.PushRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pushes)
}

// setViews replaces what Views answers.
func (r *fakeRepo) setViews(list repo.ViewList, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.views, r.viewsErr = list, err
}

// Records returns every request Record received, in order.
func (r *fakeRepo) Records() []repo.RecordRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

// readResult is one answer of fakeFiles.Read.
type readResult struct {
	doc workspace.Document
	err error
}

// statResult is one answer of fakeFiles.Stat.
type statResult struct {
	info fs.FileInfo
	err  error
}

// fileInfo is a fs.FileInfo of a given size and mode.
type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return time.Time{} }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }

// regular is the statResult of a regular file of size bytes.
func regular(size int64) statResult {
	return statResult{info: fileInfo{size: size, mode: 0o644}}
}

// fakeFiles is an in-memory editor.Files. Read answers from reads by path,
// and Stat from stats by path, each with fs.ErrNotExist for any other; Write
// runs write, or fails when it is nil.
type fakeFiles struct {
	flight *inflight

	mu      sync.Mutex
	listing workspace.Listing
	listErr error
	reads   map[string]readResult
	stats   map[string]statResult
	write   func(p workspace.Path, base, text string) (workspace.Document, error)
	calls   []call
}

var _ editor.Files = (*fakeFiles)(nil)

func (f *fakeFiles) record(op, arg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{Op: op, Arg: arg})
}

func (f *fakeFiles) Ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ops []string
	for _, c := range f.calls {
		ops = append(ops, c.Op)
	}
	return ops
}

// Calls returns every call f received, in order.
func (f *fakeFiles) Calls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeFiles) Stat(p workspace.Path) (fs.FileInfo, error) {
	f.flight.enter()
	defer f.flight.exit()
	f.record("Stat", p.String())
	f.mu.Lock()
	defer f.mu.Unlock()
	res, ok := f.stats[p.String()]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return res.info, res.err
}

func (f *fakeFiles) List() (workspace.Listing, error) {
	f.flight.enter()
	defer f.flight.exit()
	f.record("List", "")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listing, f.listErr
}

func (f *fakeFiles) Read(p workspace.Path) (workspace.Document, error) {
	f.flight.enter()
	defer f.flight.exit()
	f.record("Read", p.String())
	f.mu.Lock()
	defer f.mu.Unlock()
	res, ok := f.reads[p.String()]
	if !ok {
		return workspace.Document{}, fs.ErrNotExist
	}
	return res.doc, res.err
}

func (f *fakeFiles) Write(p workspace.Path, base, text string) (workspace.Document, error) {
	f.flight.enter()
	defer f.flight.exit()
	f.record("Write", p.String())
	f.mu.Lock()
	write := f.write
	f.mu.Unlock()
	if write == nil {
		return workspace.Document{}, fs.ErrPermission
	}
	return write(p, base, text)
}
