package atomicrpc_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
)

// testSocket is the socket path every test dials. Nothing is ever opened at
// it: the bufconn dialer ignores it after recording it.
const testSocket = "/run/atomicd/atomicd.sock"

// bufDialer makes a bufconn listener an [atomicrpc.Dialer]. It sends every
// path it is asked to dial on paths, when paths is not nil.
type bufDialer struct {
	listener *bufconn.Listener
	paths    chan<- string
}

func (d bufDialer) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	if d.paths != nil {
		d.paths <- path
	}
	return d.listener.DialContext(ctx)
}

// failingDialer is a Dialer whose every dial fails.
type failingDialer struct{ err error }

func (d failingDialer) DialUnix(context.Context, string) (net.Conn, error) { return nil, d.err }

// call is what a fake server observed of one call: the method, the contract
// versions and x-other values in its metadata, whether its context had a
// deadline, and a copy of its request.
type call struct {
	method      string
	versions    []string
	other       []string
	hasDeadline bool
	req         proto.Message
}

// The fakes embed the generated Unimplemented…Server types, as the generated
// servers require. This is the embedding CLAUDE.md allows: each fake
// deliberately offers that type's whole method set, and overrides only the
// methods the client calls. A nil handler answers Unimplemented.

type fakeDaemon struct {
	atomicpb.UnimplementedDaemonServiceServer
	capabilities func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error)
	resolve      func(context.Context, *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error)
}

func (f fakeDaemon) GetCapabilities(ctx context.Context, req *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
	if f.capabilities == nil {
		return nil, status.Error(codes.Unimplemented, "fake: GetCapabilities")
	}
	return f.capabilities(ctx, req)
}

func (f fakeDaemon) ResolveRepository(ctx context.Context, req *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
	if f.resolve == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ResolveRepository")
	}
	return f.resolve(ctx, req)
}

type fakeQuery struct {
	atomicpb.UnimplementedRepositoryQueryServiceServer
	status func(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error)
}

func (f fakeQuery) Status(ctx context.Context, req *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
	if f.status == nil {
		return nil, status.Error(codes.Unimplemented, "fake: Status")
	}
	return f.status(ctx, req)
}

type fakeMutation struct {
	atomicpb.UnimplementedRepositoryMutationServiceServer
	record func(context.Context, *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error)
}

func (f fakeMutation) Record(ctx context.Context, req *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
	if f.record == nil {
		return nil, status.Error(codes.Unimplemented, "fake: Record")
	}
	return f.record(ctx, req)
}

type fakeViews struct {
	atomicpb.UnimplementedViewServiceServer
	list     func(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error)
	create   func(context.Context, *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error)
	switchTo func(context.Context, *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error)
}

func (f fakeViews) ListViews(ctx context.Context, req *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
	if f.list == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ListViews")
	}
	return f.list(ctx, req)
}

func (f fakeViews) CreateView(ctx context.Context, req *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error) {
	if f.create == nil {
		return nil, status.Error(codes.Unimplemented, "fake: CreateView")
	}
	return f.create(ctx, req)
}

func (f fakeViews) SwitchView(ctx context.Context, req *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error) {
	if f.switchTo == nil {
		return nil, status.Error(codes.Unimplemented, "fake: SwitchView")
	}
	return f.switchTo(ctx, req)
}

type fakeSync struct {
	atomicpb.UnimplementedSyncServiceServer
	remotes func(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error)
	push    func(context.Context, *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error)
}

func (f fakeSync) ListRemotes(ctx context.Context, req *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
	if f.remotes == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ListRemotes")
	}
	return f.remotes(ctx, req)
}

func (f fakeSync) PushChanges(ctx context.Context, req *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
	if f.push == nil {
		return nil, status.Error(codes.Unimplemented, "fake: PushChanges")
	}
	return f.push(ctx, req)
}

type fakeSetup struct {
	setuppb.UnimplementedSetupServiceServer
	state       func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error)
	workspaces  func(context.Context, *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error)
	projects    func(context.Context, *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error)
	remoteViews func(context.Context, *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error)
	clone       func(context.Context, *setuppb.StartCloneRequest) (*setuppb.SetupState, error)
}

func (f fakeSetup) GetSetupState(ctx context.Context, req *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
	if f.state == nil {
		return nil, status.Error(codes.Unimplemented, "fake: GetSetupState")
	}
	return f.state(ctx, req)
}

func (f fakeSetup) ListWorkspaces(ctx context.Context, req *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
	if f.workspaces == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ListWorkspaces")
	}
	return f.workspaces(ctx, req)
}

func (f fakeSetup) ListProjects(ctx context.Context, req *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error) {
	if f.projects == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ListProjects")
	}
	return f.projects(ctx, req)
}

func (f fakeSetup) ListRemoteViews(ctx context.Context, req *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
	if f.remoteViews == nil {
		return nil, status.Error(codes.Unimplemented, "fake: ListRemoteViews")
	}
	return f.remoteViews(ctx, req)
}

func (f fakeSetup) StartClone(ctx context.Context, req *setuppb.StartCloneRequest) (*setuppb.SetupState, error) {
	if f.clone == nil {
		return nil, status.Error(codes.Unimplemented, "fake: StartClone")
	}
	return f.clone(ctx, req)
}

// fakes is one fake sidecar: a server per service the client calls.
type fakes struct {
	daemon   fakeDaemon
	query    fakeQuery
	mutation fakeMutation
	views    fakeViews
	sync     fakeSync
	setup    fakeSetup
}

// sidecar is a running fake sidecar on a bufconn listener.
type sidecar struct {
	listener *bufconn.Listener
	calls    chan call // every call, in the order the server saw them
}

// serve starts f on a bufconn listener, stopped when the test ends.
func serve(t *testing.T, f fakes) *sidecar {
	t.Helper()
	s := &sidecar{
		listener: bufconn.Listen(1 << 20),
		calls:    make(chan call, 64),
	}
	observe := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		_, hasDeadline := ctx.Deadline()
		s.calls <- call{
			method:      info.FullMethod,
			versions:    md.Get("x-atomic-contract-version"),
			other:       md.Get("x-other"),
			hasDeadline: hasDeadline,
			req:         proto.Clone(req.(proto.Message)),
		}
		return handler(ctx, req)
	}
	srv := grpc.NewServer(grpc.UnaryInterceptor(observe))
	atomicpb.RegisterDaemonServiceServer(srv, f.daemon)
	atomicpb.RegisterRepositoryQueryServiceServer(srv, f.query)
	atomicpb.RegisterRepositoryMutationServiceServer(srv, f.mutation)
	atomicpb.RegisterViewServiceServer(srv, f.views)
	atomicpb.RegisterSyncServiceServer(srv, f.sync)
	setuppb.RegisterSetupServiceServer(srv, f.setup)

	served := make(chan error, 1)
	go func() { served <- srv.Serve(s.listener) }()
	t.Cleanup(func() {
		srv.Stop()
		<-served
	})
	return s
}

// dial connects to s through [atomicrpc.Dial].
func (s *sidecar) dial(t *testing.T) *grpc.ClientConn {
	t.Helper()
	conn, err := atomicrpc.Dial(bufDialer{listener: s.listener}, testSocket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// client returns a client of s, connected through [atomicrpc.Dial].
func (s *sidecar) client(t *testing.T) *atomicrpc.Client {
	t.Helper()
	c, err := atomicrpc.New(s.dial(t), testRandom())
	require.NoError(t, err)
	return c
}

// next returns the next call s observed. The call has always been observed
// by the time the client's call returns, because the server's interceptor
// sends it before the handler runs.
func (s *sidecar) next(t *testing.T) call {
	t.Helper()
	select {
	case c := <-s.calls:
		return c
	default:
		require.FailNow(t, "the fake sidecar observed no call")
		return call{}
	}
}

// testRandom is a fixed random source.
func testRandom() *bytes.Reader { return bytes.NewReader(bytes.Repeat([]byte{0x5a}, 1024)) }

// testRef is the repository every fake resolves.
func testRef() *atomicpb.RepositoryRef {
	ws := "ws-1"
	return &atomicpb.RepositoryRef{Authority: "local", RepositoryId: []byte{1, 2, 3, 4}, WorkspaceId: &ws}
}

// resolved is a ResolveRepository handler that resolves testRef at root, on
// view.
func resolved(root, view string) func(context.Context, *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
	return func(context.Context, *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
		return &atomicpb.ResolveRepositoryResponse{
			Repository: testRef(),
			Workspace: &atomicpb.WorkspaceInfo{
				WorkspaceId: "ws-1",
				RootPath:    root,
				CurrentView: &atomicpb.ViewRef{ViewId: []byte{9}, Name: proto.String(view)},
			},
		}, nil
	}
}

// openRepo starts f, with a resolve handler added when f has none, and
// returns the sidecar and a resolved repository. The resolve call is consumed
// from the sidecar's calls.
func openRepo(t *testing.T, f fakes) (*sidecar, *atomicrpc.Repo) {
	t.Helper()
	if f.daemon.resolve == nil {
		f.daemon.resolve = resolved("/workspace/doc", "main")
	}
	s := serve(t, f)
	r, err := s.client(t).Resolve(t.Context(), "/workspace/doc")
	require.NoError(t, err)
	s.next(t)
	return s, r
}

// expiringContext is a context whose deadline the test decides has passed,
// so that no test reads the clock. Until expire is called it is never done;
// afterwards its Err is context.DeadlineExceeded. It embeds its parent
// deliberately, offering the parent's Value and Deadline as its own.
type expiringContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newExpiringContext(parent context.Context) *expiringContext {
	return &expiringContext{Context: parent, done: make(chan struct{})}
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expiringContext) expire() { c.once.Do(func() { close(c.done) }) }
