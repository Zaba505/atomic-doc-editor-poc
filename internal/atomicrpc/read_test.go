package atomicrpc_test

import (
	"context"
	"encoding/base32"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// merkleValue is a 32-byte hash value.
const merkleValue = "0123456789abcdef0123456789abcdef"

// merkleBase32 is merkleValue's expected rendering: RFC 4648 base32, standard
// alphabet, no padding.
func merkleBase32() string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(merkleValue))
}

func statusAnswering(res *atomicpb.StatusResponse) fakes {
	return fakes{query: fakeQuery{status: func(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
		return res, nil
	}}}
}

func TestRepo_Status(t *testing.T) {
	t.Parallel()
	_, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{
		View:            "draft-1",
		ViewMerkle:      &atomicpb.Hash{Value: []byte(merkleValue), Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3},
		NeedsReindex:    true,
		StaleIndexCount: 3,
		Files: []*atomicpb.FileStatusEntry{
			{Path: "b.md", Status: atomicpb.FileStatus_FILE_STATUS_MODIFIED},
			{Path: "a.md", Status: atomicpb.FileStatus_FILE_STATUS_ADDED},
		},
	}))
	got, err := r.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, repo.Status{
		SchemaVersion:   1,
		RepositoryRoot:  "/workspace/doc",
		View:            "draft-1",
		State:           merkleBase32(),
		Clean:           false,
		NeedsReindex:    true,
		StaleIndexCount: 3,
		Entries: []repo.StatusEntry{
			{Path: "a.md", Status: "added", Code: "A"},
			{Path: "b.md", Status: "modified", Code: "M"},
		},
	}, got)
	require.NotContains(t, got.State, "=")
}

func TestRepo_Status_clean(t *testing.T) {
	t.Parallel()
	_, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{View: "main"}))
	got, err := r.Status(t.Context())
	require.NoError(t, err)
	require.True(t, got.Clean)
	require.Empty(t, got.Entries)
	require.Empty(t, got.State, "view_merkle unset")
}

func TestRepo_Status_entries(t *testing.T) {
	t.Parallel()
	details := func(s string) *string { return &s }
	tests := []struct {
		name    string
		status  atomicpb.FileStatus
		details *string
		want    repo.StatusEntry
	}{
		{"modified", atomicpb.FileStatus_FILE_STATUS_MODIFIED, nil, repo.StatusEntry{Status: "modified", Code: "M"}},
		{"modified with other details", atomicpb.FileStatus_FILE_STATUS_MODIFIED, details("content changed"), repo.StatusEntry{Status: "modified", Code: "M", Details: details("content changed")}},
		{"type changed", atomicpb.FileStatus_FILE_STATUS_MODIFIED, details("file type changed"), repo.StatusEntry{Status: "type_changed", Code: "T", Details: details("file type changed")}},
		{"permissions changed", atomicpb.FileStatus_FILE_STATUS_MODIFIED, details("file permissions changed"), repo.StatusEntry{Status: "permissions_changed", Code: "P", Details: details("file permissions changed")}},
		{"deleted", atomicpb.FileStatus_FILE_STATUS_DELETED, nil, repo.StatusEntry{Status: "deleted", Code: "D"}},
		{"untracked", atomicpb.FileStatus_FILE_STATUS_UNTRACKED, nil, repo.StatusEntry{Status: "untracked", Code: "?"}},
		{"added", atomicpb.FileStatus_FILE_STATUS_ADDED, nil, repo.StatusEntry{Status: "added", Code: "A"}},
		{"conflicted", atomicpb.FileStatus_FILE_STATUS_CONFLICTED, details("both modified"), repo.StatusEntry{Status: "conflicted", Code: "C", Details: details("both modified")}},
		{"pending untrack", atomicpb.FileStatus_FILE_STATUS_PENDING_UNTRACK, nil, repo.StatusEntry{Status: "pending_untrack", Code: "U"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{
				View:  "main",
				Files: []*atomicpb.FileStatusEntry{{Path: "docs/x.md", Status: tt.status, Details: tt.details}},
			}))
			got, err := r.Status(t.Context())
			require.NoError(t, err)
			want := tt.want
			want.Path = "docs/x.md"
			require.Equal(t, []repo.StatusEntry{want}, got.Entries)
			require.False(t, got.Clean)
		})
	}

	for _, unknown := range []atomicpb.FileStatus{atomicpb.FileStatus_FILE_STATUS_UNSPECIFIED, atomicpb.FileStatus(99)} {
		t.Run("unknown "+unknown.String(), func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{
				View:  "main",
				Files: []*atomicpb.FileStatusEntry{{Path: "docs/x.md", Status: unknown}},
			}))
			_, err := r.Status(t.Context())
			var re *repo.Error
			require.ErrorAs(t, err, &re)
			require.Equal(t, "status", re.Op)
			require.Equal(t, repo.Internal, re.Kind)
			require.NotEmpty(t, re.Message)
		})
	}
}

func TestRepo_Status_sendsTheRepository(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{View: "main"}))
	_, err := r.Status(t.Context())
	require.NoError(t, err)
	require.True(t, proto.Equal(&atomicpb.StatusRequest{Repository: testRef()}, s.next(t).req))
}

func TestRepo_Tracked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files []*atomicpb.FileStatusEntry
		want  bool
	}{
		{"exact untracked entry", []*atomicpb.FileStatusEntry{{Path: "docs/a.md", Status: atomicpb.FileStatus_FILE_STATUS_UNTRACKED}}, false},
		{"untracked entry for another path", []*atomicpb.FileStatusEntry{{Path: "docs/a.md.bak", Status: atomicpb.FileStatus_FILE_STATUS_UNTRACKED}}, true},
		{"modified entry", []*atomicpb.FileStatusEntry{{Path: "docs/a.md", Status: atomicpb.FileStatus_FILE_STATUS_MODIFIED}}, true},
		{"no entry", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{View: "main", Files: tt.files}))
			got, err := r.Tracked(t.Context(), "docs/a.md")
			require.NoError(t, err)
			require.Equal(t, tt.want, got)

			yes := true
			require.True(t, proto.Equal(&atomicpb.StatusRequest{
				Repository: testRef(),
				Options: &atomicpb.StatusOptions{
					PathFilters:      []string{"docs/a.md"},
					IncludeUntracked: &yes,
					IncludeIgnored:   &yes,
				},
			}, s.next(t).req))
		})
	}
}

func TestRepo_pathsAreNeverNormalised(t *testing.T) {
	t.Parallel()
	// Paths that a normaliser would rewrite.
	odd := []string{"docs//a.md", "docs/./a.md", "docs/sub/../a.md", "Docs/A B/ünï.md"}
	for _, p := range odd {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			s, r := openRepo(t, statusAnswering(&atomicpb.StatusResponse{
				View:  "main",
				Files: []*atomicpb.FileStatusEntry{{Path: p, Status: atomicpb.FileStatus_FILE_STATUS_UNTRACKED}},
			}))

			tracked, err := r.Tracked(t.Context(), p)
			require.NoError(t, err)
			require.False(t, tracked, "the entry for exactly p counts")
			req, ok := s.next(t).req.(*atomicpb.StatusRequest)
			require.True(t, ok)
			require.Equal(t, []string{p}, req.GetOptions().GetPathFilters())

			st, err := r.Status(t.Context())
			require.NoError(t, err)
			require.Equal(t, p, st.Entries[0].Path)
		})
	}
}

func TestRepo_Views(t *testing.T) {
	t.Parallel()
	parent := "main"
	own, inherited := uint64(2), uint64(5)
	s, r := openRepo(t, fakes{views: fakeViews{list: func(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
		return &atomicpb.ListViewsResponse{Views: []*atomicpb.ViewInfo{
			{
				Name: "zeta", Scope: atomicpb.ViewScope_VIEW_SCOPE_DRAFT, Parent: &parent,
				Head: &atomicpb.Hash{Value: []byte(merkleValue)}, ChangeCount: 7, Current: true,
				OwnChangeCount: &own, InheritedChangeCount: &inherited,
			},
			{Name: "main", Scope: atomicpb.ViewScope_VIEW_SCOPE_SHARED, ChangeCount: 5},
		}}, nil
	}}})

	got, err := r.Views(t.Context())
	require.NoError(t, err)

	root, current, state := "/workspace/doc", "zeta", merkleBase32()
	two, five := 2, 5
	require.Equal(t, repo.ViewList{
		SchemaVersion:  1,
		Source:         "local",
		RepositoryRoot: &root,
		CurrentView:    &current,
		Views: []repo.View{
			{Name: "main", Scope: "shared", ChangeCount: 5},
			{
				Name: "zeta", Current: true, Scope: "draft", Parent: &parent, ChangeCount: 7,
				OwnChangeCount: &two, InheritedChangeCount: &five, State: &state,
			},
		},
	}, got)
	require.Nil(t, got.Views[0].State, "head unset")
	require.Nil(t, got.Views[0].SetID)
	require.Nil(t, got.Views[1].SetID)
	require.True(t, proto.Equal(&atomicpb.ListViewsRequest{Repository: testRef()}, s.next(t).req))
}

func TestRepo_Views_unknownScope(t *testing.T) {
	t.Parallel()
	_, r := openRepo(t, fakes{views: fakeViews{list: func(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
		return &atomicpb.ListViewsResponse{Views: []*atomicpb.ViewInfo{{Name: "main"}}}, nil
	}}})
	_, err := r.Views(t.Context())
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, "views", re.Op)
	require.Equal(t, repo.Internal, re.Kind)
}

func TestRepo_Remotes(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-token"
	s, r := openRepo(t, fakes{sync: fakeSync{remotes: func(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
		return &atomicpb.ListRemotesResponse{Remotes: []*atomicpb.RemoteInfo{
			{Name: "origin", Url: "https://user:" + secret + "@Tenant.atomic.storage/workspaces/w/projects/p/code?token=" + secret, Default: true},
			{Name: "mirror", Url: "ssh://" + secret + "@example.com/repo"},
		}}, nil
	}}})

	got, err := r.Remotes(t.Context())
	require.NoError(t, err)
	want, err := repo.ParseProjectURL("https://tenant.atomic.storage/workspaces/w/projects/p/code")
	require.NoError(t, err)
	require.Equal(t, []repo.Remote{
		{Name: "origin", URL: want, Default: true},
		{Name: "mirror"},
	}, got)
	for _, rm := range got {
		require.NotContains(t, rm.URL.String(), secret)
	}
	require.True(t, proto.Equal(&atomicpb.ListRemotesRequest{Repository: testRef()}, s.next(t).req))
}

func TestRepo_Remotes_none(t *testing.T) {
	t.Parallel()
	_, r := openRepo(t, fakes{sync: fakeSync{remotes: func(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
		return &atomicpb.ListRemotesResponse{}, nil
	}}})
	got, err := r.Remotes(t.Context())
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
}

func TestRepo_failuresAreRepoErrors(t *testing.T) {
	t.Parallel()
	fail := status.Error(codes.FailedPrecondition, "atomic:VIEW_STALE: the view changed")
	s := serve(t, fakes{
		daemon: fakeDaemon{
			capabilities: func(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
				return nil, fail
			},
			resolve: resolved("/workspace/doc", "main"),
		},
		query: fakeQuery{status: func(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
			return nil, fail
		}},
		views: fakeViews{list: func(context.Context, *atomicpb.ListViewsRequest) (*atomicpb.ListViewsResponse, error) {
			return nil, fail
		}},
		sync: fakeSync{remotes: func(context.Context, *atomicpb.ListRemotesRequest) (*atomicpb.ListRemotesResponse, error) {
			return nil, fail
		}},
	})
	c := s.client(t)
	r, err := c.Resolve(t.Context(), "/workspace/doc")
	require.NoError(t, err)

	check := func(op string, err error) {
		t.Helper()
		var re *repo.Error
		require.ErrorAs(t, err, &re)
		require.Equal(t, op, re.Op)
		require.Equal(t, repo.Stale, re.Kind)
		require.Equal(t, "VIEW_STALE", re.Code)
		require.Equal(t, "the view changed", re.Message)
		require.Empty(t, re.Stages)
		require.Empty(t, re.Hint)
		require.Zero(t, re.Exit)
	}
	_, err = c.Version(t.Context())
	check("version", err)
	_, err = r.Status(t.Context())
	check("status", err)
	_, err = r.Tracked(t.Context(), "a.md")
	check("tracked", err)
	_, err = r.Views(t.Context())
	check("views", err)
	_, err = r.Remotes(t.Context())
	check("remotes", err)

	s2 := serve(t, fakes{daemon: fakeDaemon{resolve: func(context.Context, *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
		return nil, status.Error(codes.NotFound, "atomic:REPOSITORY_NOT_FOUND: no repository at /x")
	}}})
	_, err = s2.client(t).Resolve(t.Context(), "/x")
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, "resolve", re.Op)
	require.Equal(t, repo.NotRepository, re.Kind)
}
