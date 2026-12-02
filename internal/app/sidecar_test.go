package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
)

// serviceSocket is DOCEDIT_ATOMICD_SOCKET in every whole-service test.
// Nothing is ever opened there: the bufconn dialer only records it.
const serviceSocket = "/run/atomicd/atomicd.sock"

// stateEncoding is how the editor renders a hash: base32 without padding.
var stateEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// bufDialer makes a bufconn listener an atomicrpc.Dialer, and records every
// path it is asked to dial.
type bufDialer struct {
	listener *bufconn.Listener

	mu    sync.Mutex
	paths []string
}

var _ atomicrpc.Dialer = (*bufDialer)(nil)

func (d *bufDialer) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	d.mu.Lock()
	d.paths = append(d.paths, path)
	d.mu.Unlock()
	return d.listener.DialContext(ctx)
}

// Paths is every path dialled so far.
func (d *bufDialer) Paths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.paths)
}

// failingDialer is an atomicrpc.Dialer whose every dial fails, as dialling
// a socket nobody listens on does.
type failingDialer struct{}

func (failingDialer) DialUnix(context.Context, string) (net.Conn, error) {
	return nil, errors.New("dial unix: connect: no such file or directory")
}

// sidecarCall is one call the fake sidecar served: its method's short name
// and a copy of its request.
type sidecarCall struct {
	method string
	req    proto.Message
}

// fakeSidecar is an atomicd that serves one working copy, at root, on view
// dev, whose origin is serviceRemote. Its status is the working copy's
// files on disk compared with what was last recorded: README.md is modified
// once its bytes differ from the recorded ones. Every field but the
// recorded bytes, the phase and the remotes is fixed before the server
// starts; those three change only under mu.
type fakeSidecar struct {
	root string
	// readme reads README.md from the working copy.
	readme func() ([]byte, error)
	// implementation is GetCapabilities' implementation_version.
	implementation string
	// resolveRoot is the root_path ResolveRepository answers; root when "".
	resolveRoot string
	// origin is origin's URL; serviceRemote when "".
	origin string
	// workingCopy is GetSetupState's working_copy; root when "".
	workingCopy string
	// unavailable is how many GetSetupState calls answer UNAVAILABLE, as a
	// sidecar still starting does, before one answers.
	unavailable int

	mu sync.Mutex
	// phase is GetSetupState's phase; PHASE_READY when unspecified.
	phase setuppb.Phase
	// remotes, when not nil, replaces the one remote, origin, that
	// ListRemotes answers.
	remotes  []*atomicpb.RemoteInfo
	recorded []byte // README.md's bytes as last recorded
	calls    []sidecarCall
}

// setPhase changes the phase GetSetupState answers, as a clone finishing
// does.
func (f *fakeSidecar) setPhase(p setuppb.Phase) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phase = p
}

// setRemotes changes what ListRemotes answers.
func (f *fakeSidecar) setRemotes(remotes []*atomicpb.RemoteInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remotes = remotes
}

// count is how many calls of method the fake served.
func (f *fakeSidecar) count(method string) int {
	n := 0
	for _, m := range f.Methods() {
		if m == method {
			n++
		}
	}
	return n
}

// Calls is every call served so far, in order.
func (f *fakeSidecar) Calls() []sidecarCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Methods is the short method name of every call served so far, in order.
func (f *fakeSidecar) Methods() []string {
	var out []string
	for _, c := range f.Calls() {
		out = append(out, c.method)
	}
	return out
}

func (f *fakeSidecar) observe(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	method := info.FullMethod[bytes.LastIndexByte([]byte(info.FullMethod), '/')+1:]
	f.mu.Lock()
	f.calls = append(f.calls, sidecarCall{method: method, req: proto.Clone(req.(proto.Message))})
	f.mu.Unlock()
	return handler(ctx, req)
}

// startupMethods is every call a successful startup on a Ready sidecar
// makes, in order.
func startupMethods() []string {
	return []string{"GetSetupState", "GetCapabilities", "ResolveRepository", "ListRemotes", "ListViews"}
}

func hashOf(b []byte) *atomicpb.Hash {
	sum := sha256.Sum256(b)
	return &atomicpb.Hash{Value: sum[:], Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3}
}

// viewHead is the head of view dev.
func viewHead() *atomicpb.Hash { return hashOf([]byte("dev head")) }

// recordedChange is the hash of every change the fake records.
func recordedChange() *atomicpb.Hash { return hashOf([]byte("the recorded change")) }

// recordedHash is recordedChange as the editor shows it.
func recordedHash() string { return stateEncoding.EncodeToString(recordedChange().GetValue()) }

func (f *fakeSidecar) ref() *atomicpb.RepositoryRef {
	ws := "ws-1"
	return &atomicpb.RepositoryRef{Authority: "local", RepositoryId: []byte{1, 2, 3, 4}, WorkspaceId: &ws}
}

// The daemon service.

type fakeDaemon struct {
	atomicpb.UnimplementedDaemonServiceServer
	f *fakeSidecar
}

func (d fakeDaemon) GetCapabilities(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
	return &atomicpb.GetCapabilitiesResponse{ProtocolVersion: 2, ImplementationVersion: d.f.implementation}, nil
}

func (d fakeDaemon) ResolveRepository(_ context.Context, req *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
	if req.GetPath() != d.f.root {
		return nil, status.Error(codes.NotFound, "atomic:REPOSITORY_NOT_FOUND: no repository at that path")
	}
	root := d.f.resolveRoot
	if root == "" {
		root = d.f.root
	}
	return &atomicpb.ResolveRepositoryResponse{
		Repository: d.f.ref(),
		Workspace: &atomicpb.WorkspaceInfo{
			WorkspaceId: "ws-1",
			RootPath:    root,
			CurrentView: &atomicpb.ViewRef{ViewId: []byte{9}, Name: proto.String("dev")},
		},
	}, nil
}

// The query service.

type fakeQuery struct {
	atomicpb.UnimplementedRepositoryQueryServiceServer
	f *fakeSidecar
}

// Status lists README.md as modified when its bytes differ from the
// recorded ones. A path filter, as Tracked sends, lists only that path.
func (q fakeQuery) Status(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
	disk, err := q.f.readme()
	if err != nil {
		return nil, status.Error(codes.Internal, "atomic:REPOSITORY: "+err.Error())
	}
	q.f.mu.Lock()
	recorded := q.f.recorded
	q.f.mu.Unlock()
	res := &atomicpb.StatusResponse{View: "dev", ViewMerkle: hashOf(recorded)}
	if !bytes.Equal(disk, recorded) {
		res.Files = []*atomicpb.FileStatusEntry{{Path: "README.md", Status: atomicpb.FileStatus_FILE_STATUS_MODIFIED}}
	}
	return res, nil
}

// The mutation service.

type fakeMutation struct {
	atomicpb.UnimplementedRepositoryMutationServiceServer
	f *fakeSidecar
}

// Record records README.md's bytes as they are on disk, and answers a
// change signed by golden.
func (m fakeMutation) Record(_ context.Context, req *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
	disk, err := m.f.readme()
	if err != nil {
		return nil, status.Error(codes.Internal, "atomic:REPOSITORY: "+err.Error())
	}
	m.f.mu.Lock()
	m.f.recorded = disk
	m.f.mu.Unlock()
	return &atomicpb.RecordResponse{Change: &atomicpb.ChangeInfo{
		Hash:         recordedChange(),
		Message:      proto.String(req.GetMessage()),
		Authors:      []*atomicpb.Author{{Name: "golden", Email: proto.String("golden@example.invalid")}},
		HasSignature: true,
	}}, nil
}

// The view service.

type fakeViews struct {
	atomicpb.UnimplementedViewServiceServer
}

func (fakeViews) ListViews(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
	own, inherited := uint64(2), uint64(0)
	return &atomicpb.ListViewsResponse{Views: []*atomicpb.ViewInfo{{
		Name:                 "dev",
		Scope:                atomicpb.ViewScope_VIEW_SCOPE_SHARED,
		Head:                 viewHead(),
		ChangeCount:          2,
		Current:              true,
		OwnChangeCount:       &own,
		InheritedChangeCount: &inherited,
	}}}, nil
}

// The sync service.

type fakeSync struct {
	atomicpb.UnimplementedSyncServiceServer
	f *fakeSidecar
}

func (s fakeSync) ListRemotes(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
	s.f.mu.Lock()
	remotes := s.f.remotes
	s.f.mu.Unlock()
	if remotes != nil {
		return &atomicpb.ListRemotesResponse{Remotes: remotes}, nil
	}
	url := s.f.origin
	if url == "" {
		url = serviceRemote
	}
	return &atomicpb.ListRemotesResponse{Remotes: []*atomicpb.RemoteInfo{{Name: "origin", Url: url, Default: true}}}, nil
}

func (fakeSync) PushChanges(context.Context, *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
	return &atomicpb.PushChangesResponse{
		PushedChanges: 1,
		Report: &atomicpb.PushReport{
			RemoteName:    "origin",
			Views:         []*atomicpb.PushViewReport{{RemoteName: "dev"}},
			TotalStored:   1,
			ViewsDeclared: 1,
		},
	}, nil
}

// The setup service.

type fakeSetup struct {
	setuppb.UnimplementedSetupServiceServer
	f *fakeSidecar
}

// GetSetupState answers UNAVAILABLE for the first f.unavailable calls, then
// the phase and the working copy.
func (s fakeSetup) GetSetupState(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
	s.f.mu.Lock()
	n := 0
	for _, c := range s.f.calls {
		if c.method == "GetSetupState" {
			n++
		}
	}
	phase := s.f.phase
	s.f.mu.Unlock()
	if n <= s.f.unavailable {
		return nil, status.Error(codes.Unavailable, "connection refused")
	}
	if phase == setuppb.Phase_PHASE_UNSPECIFIED {
		phase = setuppb.Phase_PHASE_READY
	}
	wc := s.f.workingCopy
	if wc == "" {
		wc = s.f.root
	}
	res := &setuppb.SetupState{Phase: phase, WorkingCopy: wc}
	if phase != setuppb.Phase_PHASE_UNCONFIGURED {
		res.Choice = &setuppb.Choice{Workspace: "w", Project: "p", View: "dev"}
	}
	if phase == setuppb.Phase_PHASE_CLONING {
		res.Progress = &setuppb.Progress{Step: "pulling", ChangesDone: 1, ChangesTotal: 2}
	}
	return res, nil
}

// ListWorkspaces answers one workspace, for the picker.
func (fakeSetup) ListWorkspaces(context.Context, *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
	return &setuppb.ListWorkspacesResponse{
		Server:     &setuppb.Server{Url: "https://atomic.storage", Org: "tenant", Identity: "golden"},
		Workspaces: []*setuppb.Workspace{{Slug: "w", Name: "W", Visibility: "private"}},
	}, nil
}

// serve starts f on a bufconn listener and returns the dialer that reaches
// it. The server stops when the test ends.
func (f *fakeSidecar) serve(t *testing.T) *bufDialer {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpc.UnaryInterceptor(f.observe))
	atomicpb.RegisterDaemonServiceServer(srv, fakeDaemon{f: f})
	atomicpb.RegisterRepositoryQueryServiceServer(srv, fakeQuery{f: f})
	atomicpb.RegisterRepositoryMutationServiceServer(srv, fakeMutation{f: f})
	atomicpb.RegisterViewServiceServer(srv, fakeViews{})
	atomicpb.RegisterSyncServiceServer(srv, fakeSync{f: f})
	setuppb.RegisterSetupServiceServer(srv, fakeSetup{f: f})

	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	t.Cleanup(func() {
		srv.Stop()
		require.NoError(t, <-served)
	})
	return &bufDialer{listener: listener}
}
