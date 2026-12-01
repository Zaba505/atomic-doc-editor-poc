package atomicrpc_test

import (
	"bytes"
	"context"
	"encoding/base32"
	"errors"
	"io"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// testRequestID is the request ID testRandom gives: sixteen 0x5a bytes with
// the version and variant bits of RFC 9562's UUIDv4 set.
const testRequestID = "5a5a5a5a-5a5a-4a5a-9a5a-5a5a5a5a5a5a"

// uuidV4 is the string form of a UUIDv4: version 4, variant 10.
var uuidV4 = regexp.MustCompile(`\A[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\z`)

// changeHash is a 32-byte change hash value.
const changeHash = "fedcba9876543210fedcba9876543210"

// signedChange is a signed change, as a successful Record returns it.
func signedChange() *atomicpb.ChangeInfo {
	return &atomicpb.ChangeInfo{
		Hash:         &atomicpb.Hash{Value: []byte(changeHash), Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3},
		Message:      proto.String("tidy up"),
		Authors:      []*atomicpb.Author{{Name: "alice", Email: proto.String("alice@example.invalid")}, {Name: "bob"}},
		HasSignature: true,
	}
}

// recording is a fake whose Record answers res.
func recording(res *atomicpb.RecordResponse) fakes {
	return fakes{mutation: fakeMutation{record: func(context.Context, *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
		return res, nil
	}}}
}

// requireNoCall checks that s observed no call since the last one consumed.
func requireNoCall(t *testing.T, s *sidecar) {
	t.Helper()
	select {
	case c := <-s.calls:
		require.FailNow(t, "the fake sidecar observed a call", c.method)
	default:
	}
}

// requireRepoError checks that err is a *repo.Error with op and kind, and
// returns it.
func requireRepoError(t *testing.T, err error, op string, kind repo.Kind) *repo.Error {
	t.Helper()
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, op, re.Op)
	require.Equal(t, kind, re.Kind)
	return re
}

func TestRepo_Record(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: signedChange()}))

	got, err := r.Record(t.Context(), repo.RecordRequest{
		Identity: "someone else",
		Message:  "tidy up\n\nbody",
		Paths:    []string{"z.md", "a.md", "docs/m.md", "./docs//x.md"},
		Expected: merkleBase32(),
	})
	require.NoError(t, err)
	require.Equal(t, repo.Change{
		Hash:    stateEncodingOf([]byte(changeHash)),
		Message: "tidy up",
		Authors: []repo.Author{{Name: "alice", Email: "alice@example.invalid"}, {Name: "bob", Email: ""}},
	}, got)
	require.Len(t, got.Hash, 52)

	c := s.next(t)
	require.Equal(t, "/atomic.RepositoryMutationService/Record", c.method)
	require.Equal(t, []string{"2"}, c.versions)
	want := &atomicpb.RecordRequest{
		Repository: testRef(),
		Meta:       &atomicpb.RequestMeta{RequestId: testRequestID},
		Message:    "tidy up\n\nbody",
		Paths:      []string{"z.md", "a.md", "docs/m.md", "./docs//x.md"},
		Expected: &atomicpb.ExpectedState{Kind: &atomicpb.ExpectedState_MerkleRoot{
			MerkleRoot: &atomicpb.Hash{Value: []byte(merkleValue), Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3},
		}},
	}
	require.True(t, proto.Equal(want, c.req), "sent %v", c.req)

	sent := c.req.(*atomicpb.RecordRequest)
	require.Nil(t, sent.Author, "SD4: the client never names an author")
	require.Nil(t, sent.IdentityName, "SD4: the client never names an identity")
	require.Nil(t, sent.AiAuthorship)
}

// stateEncodingOf is b in RFC 4648 base32, standard alphabet, no padding.
func stateEncodingOf(b []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

func TestRepo_Record_withoutAFence(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: signedChange()}))
	_, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
	require.NoError(t, err)

	sent := s.next(t).req.(*atomicpb.RecordRequest)
	require.Nil(t, sent.Expected)
	require.True(t, proto.Equal(&atomicpb.RecordRequest{
		Repository: testRef(),
		Meta:       &atomicpb.RequestMeta{RequestId: testRequestID},
		Message:    "m",
		Paths:      []string{"a.md"},
	}, sent))
}

func TestRepo_Record_refuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  repo.RecordRequest
	}{
		{"nil paths", repo.RecordRequest{Message: "m"}},
		{"empty paths", repo.RecordRequest{Message: "m", Paths: []string{}}},
		{"a fence that is not base32", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "not base32!"}},
		{"a fence in lower case", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "mfrgg"}},
		{"a padded fence", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "MFRGG==="}},
		{"a fence of impossible length", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "A"}},
		{"a fence with stray trailing bits", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "MFRGH"}},
		{"a fence that decodes to 3 bytes", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: "MFRGG"}},
		{"a fence that decodes to 33 bytes", repo.RecordRequest{Message: "m", Paths: []string{"a.md"}, Expected: stateEncodingOf([]byte(merkleValue + "x"))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: signedChange()}))
			got, err := r.Record(t.Context(), tt.req)
			re := requireRepoError(t, err, "record", repo.InvalidArgument)
			require.NotEmpty(t, re.Message)
			require.Zero(t, got)
			requireNoCall(t, s)
		})
	}
}

func TestRepo_Record_requestIDs(t *testing.T) {
	t.Parallel()

	t.Run("a fixed reader gives the exact ID", func(t *testing.T) {
		t.Parallel()
		s, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: signedChange()}))
		_, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		require.NoError(t, err)
		require.Equal(t, testRequestID, s.next(t).req.(*atomicpb.RecordRequest).GetMeta().GetRequestId())
		require.Regexp(t, uuidV4, testRequestID)
	})

	t.Run("two records get different IDs, each a UUIDv4", func(t *testing.T) {
		t.Parallel()
		random := make([]byte, 64)
		for i := range random {
			random[i] = byte(i * 37)
		}
		f := recording(&atomicpb.RecordResponse{Change: signedChange()})
		f.daemon.resolve = resolved("/workspace/doc", "main")
		s := serve(t, f)
		c, err := atomicrpc.New(s.dial(t), bytes.NewReader(random))
		require.NoError(t, err)
		r, err := c.Resolve(t.Context(), "/workspace/doc")
		require.NoError(t, err)
		s.next(t)

		var ids []string
		for range 2 {
			_, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
			require.NoError(t, err)
			id := s.next(t).req.(*atomicpb.RecordRequest).GetMeta().GetRequestId()
			require.Regexp(t, uuidV4, id)
			ids = append(ids, id)
		}
		require.NotEqual(t, ids[0], ids[1])
		// The first sixteen bytes, with the version and variant bits set.
		require.Equal(t, "00254a6f-94b9-4e03-a84d-7297bce1062b", ids[0])
	})

	t.Run("a random source that fails sends nothing", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		f := recording(&atomicpb.RecordResponse{Change: signedChange()})
		f.daemon.resolve = resolved("/workspace/doc", "main")
		s := serve(t, f)
		c, err := atomicrpc.New(s.dial(t), io.MultiReader(bytes.NewReader([]byte{1, 2, 3}), failingReader{boom}))
		require.NoError(t, err)
		r, err := c.Resolve(t.Context(), "/workspace/doc")
		require.NoError(t, err)
		s.next(t)

		_, err = r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		requireRepoError(t, err, "record", repo.Internal)
		require.ErrorIs(t, err, boom)
		requireNoCall(t, s)
	})
}

// failingReader is a reader whose every read fails with err.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestRepo_Record_result(t *testing.T) {
	t.Parallel()

	t.Run("an unsigned change is Internal", func(t *testing.T) {
		t.Parallel()
		ch := signedChange()
		ch.HasSignature = false
		_, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: ch}))
		got, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		re := requireRepoError(t, err, "record", repo.Internal)
		require.Equal(t, "the sidecar recorded an unsigned change", re.Message)
		require.Zero(t, got)
	})

	for name, hash := range map[string]*atomicpb.Hash{
		"no hash":        nil,
		"an empty hash":  {},
		"a 31-byte hash": {Value: []byte(changeHash[1:])},
	} {
		t.Run("a change with "+name+" is Internal", func(t *testing.T) {
			t.Parallel()
			ch := signedChange()
			ch.Hash = hash
			_, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: ch}))
			got, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
			re := requireRepoError(t, err, "record", repo.Internal)
			require.Equal(t, "the sidecar recorded a change without a 32-byte hash", re.Message)
			require.Zero(t, got)
		})
	}

	t.Run("no change is Internal", func(t *testing.T) {
		t.Parallel()
		_, r := openRepo(t, recording(&atomicpb.RecordResponse{}))
		_, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		re := requireRepoError(t, err, "record", repo.Internal)
		require.NotEmpty(t, re.Message)
	})

	t.Run("a change without authors has none", func(t *testing.T) {
		t.Parallel()
		ch := signedChange()
		ch.Authors = nil
		_, r := openRepo(t, recording(&atomicpb.RecordResponse{Change: ch}))
		got, err := r.Record(t.Context(), repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		require.NoError(t, err)
		require.Empty(t, got.Authors)
	})
}

func TestRepo_CreateView(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, fakes{views: fakeViews{create: func(context.Context, *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error) {
		return &atomicpb.CreateViewResponse{}, nil
	}}})
	require.NoError(t, r.CreateView(t.Context(), "draft-2", "main"))

	c := s.next(t)
	require.Equal(t, "/atomic.ViewService/CreateView", c.method)
	require.Equal(t, []string{"2"}, c.versions)
	require.True(t, proto.Equal(&atomicpb.CreateViewRequest{
		Repository: testRef(),
		Name:       "draft-2",
		Base:       &atomicpb.CreateViewRequest_FromView{FromView: "main"},
	}, c.req), "sent %v", c.req)
	// It never switches to the new view, or calls anything else.
	requireNoCall(t, s)
}

func TestRepo_SwitchView(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, fakes{views: fakeViews{switchTo: func(context.Context, *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error) {
		return &atomicpb.SwitchViewResponse{}, nil
	}}})
	require.NoError(t, r.SwitchView(t.Context(), "draft-2"))

	c := s.next(t)
	require.Equal(t, "/atomic.ViewService/SwitchView", c.method)
	require.Equal(t, []string{"2"}, c.versions)
	sent := c.req.(*atomicpb.SwitchViewRequest)
	require.True(t, proto.Equal(&atomicpb.SwitchViewRequest{Repository: testRef(), View: "draft-2"}, sent), "sent %v", sent)
	require.Nil(t, sent.BypassDirtyCheck, "bypass_dirty_check is never set")
	require.False(t, sent.GetBypassDirtyCheck())
	requireNoCall(t, s)
}

// writeFailing is a fake whose three write operations fail with err.
func writeFailing(err error) fakes {
	return fakes{
		mutation: fakeMutation{record: func(context.Context, *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
			return nil, err
		}},
		views: fakeViews{
			create: func(context.Context, *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error) {
				return nil, err
			},
			switchTo: func(context.Context, *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error) {
				return nil, err
			},
		},
	}
}

// writeOps are the three write operations, each run once on r under ctx.
var writeOps = map[string]func(ctx context.Context, r *atomicrpc.Repo) error{
	"record": func(ctx context.Context, r *atomicrpc.Repo) error {
		_, err := r.Record(ctx, repo.RecordRequest{Message: "m", Paths: []string{"a.md"}})
		return err
	},
	"view create": func(ctx context.Context, r *atomicrpc.Repo) error {
		return r.CreateView(ctx, "draft-2", "main")
	},
	"view switch": func(ctx context.Context, r *atomicrpc.Repo) error {
		return r.SwitchView(ctx, "draft-2")
	},
}

func TestRepo_writeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		op      string
		err     error
		kind    repo.Kind
		code    string
		message string
	}{
		{"record", status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: Nothing to record"), repo.NothingToRecord, "CHANGE_REJECTED", "Nothing to record"},
		{"record", status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: refusing to record a.md: it contains conflict markers"), repo.ConflictMarkers, "CHANGE_REJECTED", "refusing to record a.md: it contains conflict markers"},
		{"record", status.Error(codes.FailedPrecondition, "atomic:VIEW_STALE: view 'main' has moved on"), repo.Stale, "VIEW_STALE", "view 'main' has moved on"},
		{"view switch", status.Error(codes.FailedPrecondition, "atomic:PRECONDITION_FAILED: the working copy has unrecorded changes"), repo.UnrecordedChanges, "PRECONDITION_FAILED", "the working copy has unrecorded changes"},
		{"view switch", status.Error(codes.PermissionDenied, "atomic:VIEW: view 'draft-2' not found"), repo.ViewNotFound, "VIEW", "view 'draft-2' not found"},
		{"view create", status.Error(codes.PermissionDenied, "atomic:VIEW: view 'draft-2' already exists"), repo.ViewExists, "VIEW", "view 'draft-2' already exists"},
	}
	for _, tt := range tests {
		t.Run(tt.op+" "+tt.kind.String(), func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, writeFailing(tt.err))
			err := writeOps[tt.op](t.Context(), r)
			re := requireRepoError(t, err, tt.op, tt.kind)
			require.Equal(t, tt.code, re.Code)
			require.Equal(t, tt.message, re.Message)
			require.Empty(t, re.Stages)
			require.Empty(t, re.Hint)
			require.Zero(t, re.Exit)
		})
	}
}

func TestRepo_writeTimeouts(t *testing.T) {
	t.Parallel()
	for op, run := range writeOps {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			// Each handler blocks until the client goes away.
			block := func(ctx context.Context) {
				select {
				case <-ctx.Done():
				case <-release:
				}
			}
			s, r := openRepo(t, fakes{
				mutation: fakeMutation{record: func(ctx context.Context, _ *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
					block(ctx)
					return &atomicpb.RecordResponse{Change: signedChange()}, nil
				}},
				views: fakeViews{
					create: func(ctx context.Context, _ *atomicpb.CreateViewRequest) (*atomicpb.CreateViewResponse, error) {
						block(ctx)
						return &atomicpb.CreateViewResponse{}, nil
					},
					switchTo: func(ctx context.Context, _ *atomicpb.SwitchViewRequest) (*atomicpb.SwitchViewResponse, error) {
						block(ctx)
						return &atomicpb.SwitchViewResponse{}, nil
					},
				},
			})

			ctx := newExpiringContext(t.Context())
			errs := make(chan error, 1)
			go func() { errs <- run(ctx, r) }()

			// The server has the call, and is blocking on it. An operation
			// that returns before reaching the server fails the test
			// rather than hanging it.
			select {
			case <-s.calls:
			case err := <-errs:
				require.FailNow(t, "the operation returned before the server had the call", "%v", err)
			}
			ctx.expire()

			requireRepoError(t, <-errs, op, repo.Timeout)
		})
	}
}
