package atomicrpc

import (
	"context"
	"errors"
	"io"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
)

// The contract version every call carries (sidecar design §4.2, SD7).
const (
	contractVersionKey   = "x-atomic-contract-version"
	contractVersionValue = "2"
)

// The op of each call, as it appears in a [repo.Error].
const (
	opVersion = "version"
	opResolve = "resolve"
	opStatus  = "status"
	opTracked = "tracked"
	opViews   = "views"
	opRemotes = "remotes"

	opRecord     = "record"
	opCreateView = "view create"
	opSwitchView = "view switch"
	opPush       = "push"
)

// The op of each setup call, as it appears in a [setup.Error].
const (
	opSetupState  = "setup state"
	opWorkspaces  = "workspaces"
	opProjects    = "projects"
	opRemoteViews = "remote views"
	opStartClone  = "start clone"
)

// Client calls the sidecar over Atomic's gRPC contract (sidecar design §4).
//
// It never sets a deadline of its own: every call ends when the caller's
// context does, and one whose deadline passes fails with [repo.Timeout].
// Every failed call returns a [*repo.Error], except the setup calls
// (sidecar design §12.8), which return a [*setup.Error].
type Client struct {
	daemon   atomicpb.DaemonServiceClient
	query    atomicpb.RepositoryQueryServiceClient
	mutation atomicpb.RepositoryMutationServiceClient
	views    atomicpb.ViewServiceClient
	sync     atomicpb.SyncServiceClient
	setup    setuppb.SetupServiceClient

	randomMu sync.Mutex // guards random, which need not be safe for concurrent use
	random   io.Reader  // request IDs, for the calls that carry one
}

// New returns a client that calls the sidecar over conn, usually from
// [Dial]. Every call it makes carries x-atomic-contract-version: 2, however
// conn was built. random is the source of the request IDs that Record and
// Push carry.
//
// A nil conn or random is an error.
func New(conn grpc.ClientConnInterface, random io.Reader) (*Client, error) {
	if conn == nil {
		return nil, errors.New("atomicrpc: new: the connection is nil")
	}
	if random == nil {
		return nil, errors.New("atomicrpc: new: the random source is nil")
	}
	cc := versionedConn{conn: conn}
	return &Client{
		daemon:   atomicpb.NewDaemonServiceClient(cc),
		query:    atomicpb.NewRepositoryQueryServiceClient(cc),
		mutation: atomicpb.NewRepositoryMutationServiceClient(cc),
		views:    atomicpb.NewViewServiceClient(cc),
		sync:     atomicpb.NewSyncServiceClient(cc),
		setup:    setuppb.NewSetupServiceClient(cc),
		random:   random,
	}, nil
}

// versionedConn adds the contract version to the outgoing metadata of every
// call made through conn, replacing any value already there.
type versionedConn struct {
	conn grpc.ClientConnInterface
}

func (c versionedConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	return c.conn.Invoke(withContractVersion(ctx), method, args, reply, opts...)
}

func (c versionedConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	return c.conn.NewStream(withContractVersion(ctx), desc, method, opts...)
}

func withContractVersion(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx) // a copy
	if md == nil {
		md = metadata.MD{}
	}
	md.Set(contractVersionKey, contractVersionValue)
	return metadata.NewOutgoingContext(ctx, md)
}

// Version is the sidecar's version, from GetCapabilities (§4.5).
type Version struct {
	Implementation string // the libatomic version, such as "0.22.1"
	Protocol       uint32 // the contract version, 2
}

// Version calls GetCapabilities and returns the sidecar's versions.
func (c *Client) Version(ctx context.Context) (Version, error) {
	res, err := c.daemon.GetCapabilities(ctx, &atomicpb.GetCapabilitiesRequest{})
	if err != nil {
		return Version{}, decode(opVersion, err)
	}
	return Version{
		Implementation: res.GetImplementationVersion(),
		Protocol:       res.GetProtocolVersion(),
	}, nil
}

// Repo is one repository the sidecar resolved. It holds the repository's
// reference, which every call on it sends.
type Repo struct {
	client      *Client
	ref         *atomicpb.RepositoryRef
	root        string
	currentView string
}

// Resolve calls ResolveRepository with dir, unchanged, and returns the
// repository it names. A response without a repository is [repo.Internal].
func (c *Client) Resolve(ctx context.Context, dir string) (*Repo, error) {
	res, err := c.daemon.ResolveRepository(ctx, &atomicpb.ResolveRepositoryRequest{Path: dir})
	if err != nil {
		return nil, decode(opResolve, err)
	}
	if res.GetRepository() == nil {
		return nil, internalError(opResolve, "the sidecar resolved no repository")
	}
	return &Repo{
		client:      c,
		ref:         proto.CloneOf(res.GetRepository()),
		root:        res.GetWorkspace().GetRootPath(),
		currentView: res.GetWorkspace().GetCurrentView().GetName(),
	}, nil
}

// Root is the working copy's root path, as the sidecar resolved it.
func (r *Repo) Root() string { return r.root }

// CurrentView is the name of the view the working copy was on when it was
// resolved.
func (r *Repo) CurrentView() string { return r.currentView }

// repository returns a copy of the repository's reference for one request, so that
// nothing a request does can change the one the Repo keeps.
func (r *Repo) repository() *atomicpb.RepositoryRef {
	return proto.CloneOf(r.ref)
}
