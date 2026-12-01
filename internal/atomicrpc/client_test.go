package atomicrpc_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func TestDial_refuses(t *testing.T) {
	t.Parallel()

	t.Run("nil dialer", func(t *testing.T) {
		t.Parallel()
		conn, err := atomicrpc.Dial(nil, testSocket)
		require.Error(t, err)
		require.Nil(t, conn)
	})

	for _, socket := range []string{"", "atomicd.sock", "run/atomicd/atomicd.sock", "./atomicd.sock"} {
		t.Run("socket "+socket, func(t *testing.T) {
			t.Parallel()
			conn, err := atomicrpc.Dial(failingDialer{err: errors.New("never dialled")}, socket)
			require.Error(t, err)
			require.Nil(t, conn)
		})
	}
}

func TestDial_dialsTheSocketThroughTheDialer(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{daemon: fakeDaemon{
		capabilities: func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
			return &atomicpb.GetCapabilitiesResponse{ProtocolVersion: 2}, nil
		},
	}})
	paths := make(chan string, 8)
	conn, err := atomicrpc.Dial(bufDialer{listener: s.listener, paths: paths}, testSocket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.Equal(t, "passthrough:///atomicd", conn.Target())

	c, err := atomicrpc.New(conn, testRandom())
	require.NoError(t, err)
	_, err = c.Version(t.Context())
	require.NoError(t, err)

	select {
	case p := <-paths:
		require.Equal(t, testSocket, p)
	default:
		require.FailNow(t, "the dialer was never called")
	}
}

func TestDial_failureIsUnavailable(t *testing.T) {
	t.Parallel()
	conn, err := atomicrpc.Dial(failingDialer{err: errors.New("connection refused")}, testSocket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	c, err := atomicrpc.New(conn, testRandom())
	require.NoError(t, err)

	_, err = c.Version(t.Context())
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, "version", re.Op)
	require.Equal(t, repo.Unavailable, re.Kind)
}

func TestDial_allows64MiBMessages(t *testing.T) {
	t.Parallel()
	// A response over gRPC's default 4 MiB receive limit.
	big := make([]byte, 8<<20)
	s := serve(t, fakes{daemon: fakeDaemon{
		capabilities: func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
			return &atomicpb.GetCapabilitiesResponse{ImplementationVersion: string(big)}, nil
		},
	}})
	v, err := s.client(t).Version(t.Context())
	require.NoError(t, err)
	require.Len(t, v.Implementation, len(big))
}

func TestNew_refuses(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{})
	conn := s.dial(t)

	c, err := atomicrpc.New(nil, testRandom())
	require.Error(t, err)
	require.Nil(t, c)

	c, err = atomicrpc.New(conn, nil)
	require.Error(t, err)
	require.Nil(t, c)
}

// everyOperation calls each of the client's operations once against a fake
// that answers all of them.
func everyOperation(t *testing.T, ctx context.Context, c *atomicrpc.Client) {
	t.Helper()
	_, err := c.Version(ctx)
	require.NoError(t, err)
	r, err := c.Resolve(ctx, "/workspace/doc")
	require.NoError(t, err)
	_, err = r.Status(ctx)
	require.NoError(t, err)
	_, err = r.Tracked(ctx, "a.md")
	require.NoError(t, err)
	_, err = r.Views(ctx)
	require.NoError(t, err)
	_, err = r.Remotes(ctx)
	require.NoError(t, err)
	_, err = r.Record(ctx, repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
	require.NoError(t, err)
	require.NoError(t, r.CreateView(ctx, "draft-2", "main"))
	require.NoError(t, r.SwitchView(ctx, "draft-2"))
	_, err = r.Push(ctx, repo.PushRequest{Remote: "origin", View: "main", RequestTimeout: time.Minute})
	require.NoError(t, err)
}

// answering is a fake that answers every operation the client makes.
func answering() fakes {
	return fakes{
		daemon: fakeDaemon{
			capabilities: func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
				return &atomicpb.GetCapabilitiesResponse{ProtocolVersion: 2, ImplementationVersion: "0.22.1"}, nil
			},
			resolve: resolved("/workspace/doc", "main"),
		},
		query: fakeQuery{status: func(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
			return &atomicpb.StatusResponse{View: "main"}, nil
		}},
		mutation: fakeMutation{record: func(context.Context, *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
			return &atomicpb.RecordResponse{Change: signedChange()}, nil
		}},
		views: fakeViews{
			list: func(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
				return &atomicpb.ListViewsResponse{}, nil
			},
			create: func(context.Context, *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error) {
				return &atomicpb.CreateViewResponse{}, nil
			},
			switchTo: func(context.Context, *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error) {
				return &atomicpb.SwitchViewResponse{}, nil
			},
		},
		sync: fakeSync{
			remotes: func(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
				return &atomicpb.ListRemotesResponse{}, nil
			},
			push: func(context.Context, *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
				return &atomicpb.PushChangesResponse{}, nil
			},
		},
	}
}

// everyMethod is the methods everyOperation calls, in order.
func everyMethod() []string {
	return []string{
		"/atomic.DaemonService/GetCapabilities",
		"/atomic.DaemonService/ResolveRepository",
		"/atomic.RepositoryQueryService/Status",
		"/atomic.RepositoryQueryService/Status",
		"/atomic.ViewService/ListViews",
		"/atomic.SyncService/ListRemotes",
		"/atomic.RepositoryMutationService/Record",
		"/atomic.ViewService/CreateView",
		"/atomic.ViewService/SwitchView",
		"/atomic.SyncService/PushChanges",
	}
}

func TestClient_sendsTheContractVersionOnEveryCall(t *testing.T) {
	t.Parallel()

	t.Run("through Dial", func(t *testing.T) {
		t.Parallel()
		s := serve(t, answering())
		everyOperation(t, t.Context(), s.client(t))
		for _, method := range everyMethod() {
			c := s.next(t)
			require.Equal(t, method, c.method)
			require.Equal(t, []string{"2"}, c.versions, c.method)
		}
	})

	t.Run("on a connection built without Dial", func(t *testing.T) {
		t.Parallel()
		s := serve(t, answering())
		d := bufDialer{listener: s.listener}
		conn, err := grpc.NewClient("passthrough:///elsewhere",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return d.DialUnix(ctx, testSocket) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		c, err := atomicrpc.New(conn, testRandom())
		require.NoError(t, err)

		// A version the caller set is replaced, and other metadata kept.
		ctx := metadata.AppendToOutgoingContext(t.Context(), "x-atomic-contract-version", "1", "x-other", "kept")
		everyOperation(t, ctx, c)
		for _, method := range everyMethod() {
			c := s.next(t)
			require.Equal(t, method, c.method)
			require.Equal(t, []string{"2"}, c.versions, c.method)
			require.Equal(t, []string{"kept"}, c.other, c.method)
		}
	})
}

func TestClient_setsNoDeadline(t *testing.T) {
	t.Parallel()
	s := serve(t, answering())
	everyOperation(t, t.Context(), s.client(t))
	for range everyMethod() {
		c := s.next(t)
		require.False(t, c.hasDeadline, c.method)
	}
}

func TestClient_deadlineFromTheContextIsTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s := serve(t, fakes{daemon: fakeDaemon{
		capabilities: func(ctx context.Context, _ *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
			// Blocks until the client goes away.
			select {
			case <-ctx.Done():
			case <-release:
			}
			return &atomicpb.GetCapabilitiesResponse{}, nil
		},
	}})
	c := s.client(t)

	ctx := newExpiringContext(t.Context())
	errs := make(chan error, 1)
	go func() {
		_, err := c.Version(ctx)
		errs <- err
	}()

	// The server has the call, and is blocking on it.
	got := <-s.calls
	require.Equal(t, "/atomic.DaemonService/GetCapabilities", got.method)
	ctx.expire()

	err := <-errs
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, "version", re.Op)
	require.Equal(t, repo.Timeout, re.Kind)
}

func TestClient_Version(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{daemon: fakeDaemon{
		capabilities: func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
			return &atomicpb.GetCapabilitiesResponse{ProtocolVersion: 2, ImplementationVersion: "0.22.1"}, nil
		},
	}})
	v, err := s.client(t).Version(t.Context())
	require.NoError(t, err)
	require.Equal(t, atomicrpc.Version{Implementation: "0.22.1", Protocol: 2}, v)
	require.True(t, proto.Equal(&atomicpb.GetCapabilitiesRequest{}, s.next(t).req))
}

func TestClient_Resolve(t *testing.T) {
	t.Parallel()
	s := serve(t, answering())
	c := s.client(t)

	r, err := c.Resolve(t.Context(), "/workspace/doc")
	require.NoError(t, err)
	require.Equal(t, "/workspace/doc", r.Root())
	require.Equal(t, "main", r.CurrentView())
	require.True(t, proto.Equal(&atomicpb.ResolveRepositoryRequest{Path: "/workspace/doc"}, s.next(t).req))

	// The reference is kept, and sent on every later call.
	_, err = r.Status(t.Context())
	require.NoError(t, err)
	_, err = r.Tracked(t.Context(), "a.md")
	require.NoError(t, err)
	_, err = r.Views(t.Context())
	require.NoError(t, err)
	_, err = r.Remotes(t.Context())
	require.NoError(t, err)

	type withRepository interface {
		GetRepository() *atomicpb.RepositoryRef
	}
	for range 4 {
		c := s.next(t)
		req, ok := c.req.(withRepository)
		require.True(t, ok, c.method)
		require.True(t, proto.Equal(testRef(), req.GetRepository()), c.method)
	}
}

func TestClient_Resolve_noRepository(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{daemon: fakeDaemon{
		resolve: func(context.Context, *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
			return &atomicpb.ResolveRepositoryResponse{}, nil
		},
	}})
	r, err := s.client(t).Resolve(t.Context(), "/workspace/doc")
	require.Nil(t, r)
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, "resolve", re.Op)
	require.Equal(t, repo.Internal, re.Kind)
	require.NotEmpty(t, re.Message)
}
