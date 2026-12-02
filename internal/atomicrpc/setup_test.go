package atomicrpc_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
)

// testProjectURL is the project URL the fake setup service sends, as atomicd
// builds it.
const testProjectURL = "https://acme.atomic.storage/workspaces/Docs-WS/projects/Hand_Book/code"

// mustProjectURL parses s with repo.ParseRemoteURL.
func mustProjectURL(t *testing.T, s string) repo.ProjectURL {
	t.Helper()
	u, err := repo.ParseRemoteURL(s)
	require.NoError(t, err)
	return u
}

// cloningState is a SetupState in CLONING, as atomicd sends it: the choice's
// project URL is empty until the working copy exists.
func cloningState() *setuppb.SetupState {
	return &setuppb.SetupState{
		Phase:       setuppb.Phase_PHASE_CLONING,
		WorkingCopy: "/workspace/doc",
		Choice: &setuppb.Choice{
			Workspace: "Docs-WS",
			Project:   "Hand_Book",
			View:      "draft.2",
		},
		Progress: &setuppb.Progress{Step: "applying changes", ChangesDone: 3, ChangesTotal: 7},
	}
}

// answeringSetup is a fake setup service that answers every call.
func answeringSetup() fakes {
	return fakes{setup: fakeSetup{
		state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			return &setuppb.SetupState{Phase: setuppb.Phase_PHASE_UNCONFIGURED, WorkingCopy: "/workspace/doc"}, nil
		},
		workspaces: func(context.Context, *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
			return &setuppb.ListWorkspacesResponse{}, nil
		},
		projects: func(context.Context, *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error) {
			return &setuppb.ListProjectsResponse{}, nil
		},
		remoteViews: func(context.Context, *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
			return &setuppb.ListRemoteViewsResponse{ProjectUrl: testProjectURL}, nil
		},
		clone: func(context.Context, *setuppb.StartCloneRequest) (*setuppb.SetupState, error) {
			return cloningState(), nil
		},
	}}
}

// everySetupCall calls each of the client's setup calls once.
func everySetupCall(t *testing.T, ctx context.Context, c *atomicrpc.Client) {
	t.Helper()
	_, err := c.SetupState(ctx)
	require.NoError(t, err)
	_, _, err = c.Workspaces(ctx)
	require.NoError(t, err)
	_, err = c.Projects(ctx, "Docs-WS")
	require.NoError(t, err)
	_, _, err = c.RemoteViews(ctx, "Docs-WS", "Hand_Book")
	require.NoError(t, err)
	_, err = c.StartClone(ctx, "Docs-WS", "Hand_Book", "main")
	require.NoError(t, err)
}

// everySetupMethod is the methods everySetupCall calls, in order.
func everySetupMethod() []string {
	return []string{
		"/atomicd.setup.v1.SetupService/GetSetupState",
		"/atomicd.setup.v1.SetupService/ListWorkspaces",
		"/atomicd.setup.v1.SetupService/ListProjects",
		"/atomicd.setup.v1.SetupService/ListRemoteViews",
		"/atomicd.setup.v1.SetupService/StartClone",
	}
}

func TestSetup_sendsTheContractVersionAndNoDeadline(t *testing.T) {
	t.Parallel()
	s := serve(t, answeringSetup())

	// A version the caller set is replaced, and other metadata kept.
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-atomic-contract-version", "1", "x-other", "kept")
	everySetupCall(t, ctx, s.client(t))
	for _, method := range everySetupMethod() {
		c := s.next(t)
		require.Equal(t, method, c.method)
		require.Equal(t, []string{"2"}, c.versions, c.method)
		require.Equal(t, []string{"kept"}, c.other, c.method)
		require.False(t, c.hasDeadline, c.method)
	}
}

func TestSetup_deadlineFromTheContextIsTimeout(t *testing.T) {
	t.Parallel()
	block := func(ctx context.Context) {
		<-ctx.Done()
	}
	f := fakes{setup: fakeSetup{
		state: func(ctx context.Context, _ *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			block(ctx)
			return &setuppb.SetupState{}, nil
		},
		workspaces: func(ctx context.Context, _ *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
			block(ctx)
			return &setuppb.ListWorkspacesResponse{}, nil
		},
		projects: func(ctx context.Context, _ *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error) {
			block(ctx)
			return &setuppb.ListProjectsResponse{}, nil
		},
		remoteViews: func(ctx context.Context, _ *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
			block(ctx)
			return &setuppb.ListRemoteViewsResponse{}, nil
		},
		clone: func(ctx context.Context, _ *setuppb.StartCloneRequest) (*setuppb.SetupState, error) {
			block(ctx)
			return &setuppb.SetupState{}, nil
		},
	}}

	calls := []struct {
		op   string
		call func(context.Context, *atomicrpc.Client) error
	}{
		{"setup state", func(ctx context.Context, c *atomicrpc.Client) error { _, err := c.SetupState(ctx); return err }},
		{"workspaces", func(ctx context.Context, c *atomicrpc.Client) error { _, _, err := c.Workspaces(ctx); return err }},
		{"projects", func(ctx context.Context, c *atomicrpc.Client) error { _, err := c.Projects(ctx, "ws"); return err }},
		{"remote views", func(ctx context.Context, c *atomicrpc.Client) error {
			_, _, err := c.RemoteViews(ctx, "ws", "p")
			return err
		}},
		{"start clone", func(ctx context.Context, c *atomicrpc.Client) error {
			_, err := c.StartClone(ctx, "ws", "p", "main")
			return err
		}},
	}
	for _, tc := range calls {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			s := serve(t, f)
			c := s.client(t)
			ctx := newExpiringContext(t.Context())
			errs := make(chan error, 1)
			go func() { errs <- tc.call(ctx, c) }()

			// The server has the call, and is blocking on it.
			<-s.calls
			ctx.expire()

			err := <-errs
			var se *setup.Error
			require.ErrorAs(t, err, &se)
			require.Equal(t, tc.op, se.Op)
			require.Equal(t, setup.Timeout, se.Reason)
		})
	}
}

func TestSetup_dialFailureIsUnavailable(t *testing.T) {
	t.Parallel()
	conn, err := atomicrpc.Dial(failingDialer{err: errors.New("connection refused")}, testSocket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	c, err := atomicrpc.New(conn, testRandom())
	require.NoError(t, err)

	_, err = c.SetupState(t.Context())
	var se *setup.Error
	require.ErrorAs(t, err, &se)
	require.Equal(t, "setup state", se.Op)
	require.Equal(t, setup.Unavailable, se.Reason)
}

func TestClient_SetupState(t *testing.T) {
	t.Parallel()

	t.Run("unconfigured after a failed clone", func(t *testing.T) {
		t.Parallel()
		s := serve(t, fakes{setup: fakeSetup{state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			return &setuppb.SetupState{
				Phase:       setuppb.Phase_PHASE_UNCONFIGURED,
				WorkingCopy: "/workspace/doc",
				LastFailure: &setuppb.Failure{Reason: setuppb.Reason_REASON_OFFLINE, Message: "couldn't reach https://user:pw@acme.atomic.storage/x?token=t"},
			}, nil
		}}})
		got, err := s.client(t).SetupState(t.Context())
		require.NoError(t, err)
		require.Equal(t, setup.State{
			Phase:       setup.Unconfigured,
			WorkingCopy: "/workspace/doc",
			LastFailure: &setup.Failure{Reason: setup.Offline, Message: "couldn't reach https://acme.atomic.storage/x"},
		}, got)
		require.True(t, proto.Equal(&setuppb.GetSetupStateRequest{}, s.next(t).req))
	})

	t.Run("cloning", func(t *testing.T) {
		t.Parallel()
		s := serve(t, fakes{setup: fakeSetup{state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			return cloningState(), nil
		}}})
		got, err := s.client(t).SetupState(t.Context())
		require.NoError(t, err)
		require.Equal(t, setup.State{
			Phase:       setup.Cloning,
			WorkingCopy: "/workspace/doc",
			Choice: &setup.Choice{
				Workspace: "Docs-WS",
				Project:   "Hand_Book",
				View:      "draft.2",
			},
			Progress: &setup.Progress{Step: "applying changes", ChangesDone: 3, ChangesTotal: 7},
		}, got)
	})

	t.Run("ready", func(t *testing.T) {
		t.Parallel()
		s := serve(t, fakes{setup: fakeSetup{state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			st := cloningState()
			st.Phase = setuppb.Phase_PHASE_READY
			st.Choice.ProjectUrl = testProjectURL
			st.Progress = nil
			return st, nil
		}}})
		got, err := s.client(t).SetupState(t.Context())
		require.NoError(t, err)
		require.Equal(t, setup.State{
			Phase:       setup.Ready,
			WorkingCopy: "/workspace/doc",
			Choice: &setup.Choice{
				Workspace:  "Docs-WS",
				Project:    "Hand_Book",
				View:       "draft.2",
				ProjectURL: mustProjectURL(t, testProjectURL),
			},
		}, got)
	})

	t.Run("ready without an origin", func(t *testing.T) {
		t.Parallel()
		s := serve(t, fakes{setup: fakeSetup{state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			st := cloningState()
			st.Phase = setuppb.Phase_PHASE_READY
			st.Choice = &setuppb.Choice{View: "main"}
			st.Progress = nil
			return st, nil
		}}})
		got, err := s.client(t).SetupState(t.Context())
		require.NoError(t, err)
		require.Equal(t, setup.Ready, got.Phase)
		require.Equal(t, &setup.Choice{View: "main"}, got.Choice)
	})
}

func TestClient_SetupState_failureReasons(t *testing.T) {
	t.Parallel()
	for wire, want := range map[setuppb.Reason]setup.Reason{
		setuppb.Reason_REASON_CONFIG:      setup.Config,
		setuppb.Reason_REASON_AUTH:        setup.Auth,
		setuppb.Reason_REASON_OFFLINE:     setup.Offline,
		setuppb.Reason_REASON_NOT_FOUND:   setup.NotFound,
		setuppb.Reason_REASON_REMOTE:      setup.Remote,
		setuppb.Reason_REASON_TIMEOUT:     setup.Timeout,
		setuppb.Reason_REASON_CLONE:       setup.Clone,
		setuppb.Reason_REASON_INTERRUPTED: setup.Interrupted,
		setuppb.Reason_REASON_UNSPECIFIED: setup.Internal,
		setuppb.Reason(99):                setup.Internal,
	} {
		t.Run(wire.String(), func(t *testing.T) {
			t.Parallel()
			s := serve(t, fakes{setup: fakeSetup{state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
				return &setuppb.SetupState{
					Phase:       setuppb.Phase_PHASE_UNCONFIGURED,
					LastFailure: &setuppb.Failure{Reason: wire, Message: "it failed"},
				}, nil
			}}})
			got, err := s.client(t).SetupState(t.Context())
			require.NoError(t, err)
			require.Equal(t, &setup.Failure{Reason: want, Message: "it failed"}, got.LastFailure)
		})
	}
}

func TestClient_SetupState_unusableResponseIsInternal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		state *setuppb.SetupState
	}{
		{"unspecified phase", &setuppb.SetupState{}},
		{"unknown phase", &setuppb.SetupState{Phase: setuppb.Phase(42)}},
		{"project URL the parser refuses", &setuppb.SetupState{
			Phase:  setuppb.Phase_PHASE_READY,
			Choice: &setuppb.Choice{Workspace: "w", Project: "p", View: "main", ProjectUrl: "http://user:secret@acme.atomic.storage/elsewhere"},
		}},
		{"project URL that is not https", &setuppb.SetupState{
			Phase:  setuppb.Phase_PHASE_CLONING,
			Choice: &setuppb.Choice{Workspace: "w", Project: "p", View: "main", ProjectUrl: "http://acme.atomic.storage/workspaces/w/projects/p/code"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := serve(t, fakes{setup: fakeSetup{
				state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
					return tc.state, nil
				},
				clone: func(context.Context, *setuppb.StartCloneRequest) (*setuppb.SetupState, error) {
					return tc.state, nil
				},
			}})
			c := s.client(t)

			got, err := c.SetupState(t.Context())
			require.Equal(t, setup.State{}, got)
			var se *setup.Error
			require.ErrorAs(t, err, &se)
			require.Equal(t, "setup state", se.Op)
			require.Equal(t, setup.Internal, se.Reason)
			require.NotEmpty(t, se.Message)
			require.NotContains(t, se.Message, "secret")
			require.NotContains(t, se.Error(), "secret")

			got, err = c.StartClone(t.Context(), "w", "p", "main")
			require.Equal(t, setup.State{}, got)
			require.ErrorAs(t, err, &se)
			require.Equal(t, "start clone", se.Op)
			require.Equal(t, setup.Internal, se.Reason)
		})
	}
}

func TestClient_Workspaces(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{setup: fakeSetup{workspaces: func(context.Context, *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
		return &setuppb.ListWorkspacesResponse{
			Server: &setuppb.Server{Url: "https://atomic.storage", Org: "acme", Identity: "docedit-sidecar"},
			// Not the order a sort would give: the sidecar's order is kept.
			Workspaces: []*setuppb.Workspace{
				{Slug: "zeta", Name: "Zeta", Visibility: "private"},
				{Slug: "Alpha", Name: "Alpha team", Visibility: "public"},
			},
		}, nil
	}}})
	server, workspaces, err := s.client(t).Workspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, setup.Server{URL: "https://atomic.storage", Org: "acme", Identity: "docedit-sidecar"}, server)
	require.Equal(t, []setup.Workspace{
		{Slug: "zeta", Name: "Zeta", Visibility: "private"},
		{Slug: "Alpha", Name: "Alpha team", Visibility: "public"},
	}, workspaces)
	require.True(t, proto.Equal(&setuppb.ListWorkspacesRequest{}, s.next(t).req))
}

func TestClient_Workspaces_none(t *testing.T) {
	t.Parallel()
	s := serve(t, answeringSetup())
	server, workspaces, err := s.client(t).Workspaces(t.Context())
	require.NoError(t, err)
	require.Equal(t, setup.Server{}, server)
	require.NotNil(t, workspaces)
	require.Empty(t, workspaces)
}

func TestClient_Projects(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{setup: fakeSetup{projects: func(context.Context, *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error) {
		return &setuppb.ListProjectsResponse{Projects: []*setuppb.Project{
			{Slug: "zz", Name: "Last", DefaultView: "main", Visibility: "private"},
			{Slug: "Hand_Book", Name: "Handbook", DefaultView: "dev", Visibility: "public", Description: proto.String("The team handbook")},
		}}, nil
	}}})
	projects, err := s.client(t).Projects(t.Context(), " Docs-WS ")
	require.NoError(t, err)
	require.Equal(t, []setup.Project{
		{Slug: "zz", Name: "Last", DefaultView: "main", Visibility: "private"},
		{Slug: "Hand_Book", Name: "Handbook", DefaultView: "dev", Visibility: "public", Description: "The team handbook"},
	}, projects)
	// The slug is passed through unchanged, spaces and case included.
	require.True(t, proto.Equal(&setuppb.ListProjectsRequest{Workspace: " Docs-WS "}, s.next(t).req))
}

func TestClient_Projects_none(t *testing.T) {
	t.Parallel()
	s := serve(t, answeringSetup())
	projects, err := s.client(t).Projects(t.Context(), "Docs-WS")
	require.NoError(t, err)
	require.NotNil(t, projects)
	require.Empty(t, projects)
}

func TestClient_RemoteViews(t *testing.T) {
	t.Parallel()
	s := serve(t, fakes{setup: fakeSetup{remoteViews: func(context.Context, *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
		return &setuppb.ListRemoteViewsResponse{
			ProjectUrl: testProjectURL,
			Views: []*setuppb.RemoteView{
				{Name: "main", Scope: "shared", ChangeCount: 12},
				{Name: "dev", Scope: "draft", Parent: proto.String("main"), ChangeCount: 14},
			},
		}, nil
	}}})
	u, views, err := s.client(t).RemoteViews(t.Context(), "Docs-WS", "Hand_Book")
	require.NoError(t, err)
	require.Equal(t, mustProjectURL(t, testProjectURL), u)
	require.Equal(t, []setup.RemoteView{
		{Name: "main", Scope: "shared", ChangeCount: 12},
		{Name: "dev", Scope: "draft", Parent: "main", ChangeCount: 14},
	}, views)
	require.True(t, proto.Equal(&setuppb.ListRemoteViewsRequest{Workspace: "Docs-WS", Project: "Hand_Book"}, s.next(t).req))
}

func TestClient_RemoteViews_none(t *testing.T) {
	t.Parallel()
	s := serve(t, answeringSetup())
	u, views, err := s.client(t).RemoteViews(t.Context(), "Docs-WS", "Hand_Book")
	require.NoError(t, err)
	require.Equal(t, testProjectURL, u.String())
	require.NotNil(t, views)
	require.Empty(t, views)
}

func TestClient_RemoteViews_unusableProjectURLIsInternal(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"",
		"http://acme.atomic.storage/workspaces/w/projects/p/code",
		"https://user:secret@acme.atomic.storage/elsewhere",
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			s := serve(t, fakes{setup: fakeSetup{remoteViews: func(context.Context, *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
				return &setuppb.ListRemoteViewsResponse{
					ProjectUrl: raw,
					Views:      []*setuppb.RemoteView{{Name: "main", Scope: "shared"}},
				}, nil
			}}})
			u, views, err := s.client(t).RemoteViews(t.Context(), "w", "p")
			require.Equal(t, repo.ProjectURL{}, u)
			require.Nil(t, views)
			var se *setup.Error
			require.ErrorAs(t, err, &se)
			require.Equal(t, "remote views", se.Op)
			require.Equal(t, setup.Internal, se.Reason)
			require.NotContains(t, se.Message, "secret")
			require.NotContains(t, se.Error(), "secret")
		})
	}
}

func TestClient_StartClone(t *testing.T) {
	t.Parallel()
	s := serve(t, answeringSetup())
	got, err := s.client(t).StartClone(t.Context(), "Docs-WS", "Hand_Book", "draft.2")
	require.NoError(t, err)
	// atomicd answers an accepted clone with CLONING and a choice whose
	// project URL is still empty.
	require.Equal(t, setup.Cloning, got.Phase)
	require.Equal(t, &setup.Choice{
		Workspace: "Docs-WS",
		Project:   "Hand_Book",
		View:      "draft.2",
	}, got.Choice)
	require.Equal(t, &setup.Progress{Step: "applying changes", ChangesDone: 3, ChangesTotal: 7}, got.Progress)
	// The slugs and the view are passed through unchanged.
	require.True(t, proto.Equal(&setuppb.StartCloneRequest{Workspace: "Docs-WS", Project: "Hand_Book", View: "draft.2"}, s.next(t).req))
}

func TestClient_setupCallsDecodeErrors(t *testing.T) {
	t.Parallel()
	refuse := status.Error(codes.Unavailable, "atomicd:OFFLINE: couldn't reach https://acme.atomic.storage")
	s := serve(t, fakes{setup: fakeSetup{
		state: func(context.Context, *setuppb.GetSetupStateRequest) (*setuppb.SetupState, error) {
			return nil, refuse
		},
		workspaces: func(context.Context, *setuppb.ListWorkspacesRequest) (*setuppb.ListWorkspacesResponse, error) {
			return nil, refuse
		},
		projects: func(context.Context, *setuppb.ListProjectsRequest) (*setuppb.ListProjectsResponse, error) {
			return nil, refuse
		},
		remoteViews: func(context.Context, *setuppb.ListRemoteViewsRequest) (*setuppb.ListRemoteViewsResponse, error) {
			return nil, refuse
		},
		clone: func(context.Context, *setuppb.StartCloneRequest) (*setuppb.SetupState, error) {
			return nil, status.Error(codes.FailedPrecondition, "atomicd:SETUP_IN_PROGRESS: a clone is already running")
		},
	}})
	c := s.client(t)

	check := func(err error, op string, reason setup.Reason, message string) {
		t.Helper()
		var se *setup.Error
		require.ErrorAs(t, err, &se)
		require.Equal(t, op, se.Op)
		require.Equal(t, reason, se.Reason)
		require.Equal(t, message, se.Message)
	}
	const offline = "couldn't reach https://acme.atomic.storage"

	st, err := c.SetupState(t.Context())
	require.Equal(t, setup.State{}, st)
	check(err, "setup state", setup.Offline, offline)

	server, workspaces, err := c.Workspaces(t.Context())
	require.Equal(t, setup.Server{}, server)
	require.Nil(t, workspaces)
	check(err, "workspaces", setup.Offline, offline)

	projects, err := c.Projects(t.Context(), "w")
	require.Nil(t, projects)
	check(err, "projects", setup.Offline, offline)

	u, views, err := c.RemoteViews(t.Context(), "w", "p")
	require.Equal(t, repo.ProjectURL{}, u)
	require.Nil(t, views)
	check(err, "remote views", setup.Offline, offline)

	st, err = c.StartClone(t.Context(), "w", "p", "main")
	require.Equal(t, setup.State{}, st)
	check(err, "start clone", setup.SetupInProgress, "a clone is already running")
}

// TestDecodeSetup covers every row of sidecar design §12.2's error table, the
// reasons a failed clone can carry, and the decoding without a prefix of
// §12.8.
func TestDecodeSetup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     error
		reason  setup.Reason
		message string
	}{
		// §12.2's table, each with the code the sidecar sends it with.
		{"NOT_CONFIGURED", status.Error(codes.FailedPrecondition, "atomicd:NOT_CONFIGURED: the sidecar has no working copy yet"), setup.NotConfigured, "the sidecar has no working copy yet"},
		{"SETUP_IN_PROGRESS", status.Error(codes.FailedPrecondition, "atomicd:SETUP_IN_PROGRESS: a clone is already running"), setup.SetupInProgress, "a clone is already running"},
		{"ALREADY_CONFIGURED", status.Error(codes.FailedPrecondition, "atomicd:ALREADY_CONFIGURED: the working copy exists"), setup.AlreadyConfigured, "the working copy exists"},
		{"INVALID_ARGUMENT", status.Error(codes.InvalidArgument, "atomicd:INVALID_ARGUMENT: workspace slug is empty"), setup.InvalidArgument, "workspace slug is empty"},
		{"CONFIG", status.Error(codes.FailedPrecondition, "atomicd:CONFIG: config.toml has no default_org"), setup.Config, "config.toml has no default_org"},
		{"AUTH", status.Error(codes.Unauthenticated, "atomicd:AUTH: atomic.storage answered 401"), setup.Auth, "atomic.storage answered 401"},
		{"OFFLINE is not Unavailable", status.Error(codes.Unavailable, "atomicd:OFFLINE: couldn't reach https://acme.atomic.storage"), setup.Offline, "couldn't reach https://acme.atomic.storage"},
		{"NOT_FOUND", status.Error(codes.NotFound, "atomicd:NOT_FOUND: no workspace docs"), setup.NotFound, "no workspace docs"},
		{"REMOTE", status.Error(codes.Unknown, "atomicd:REMOTE: atomic.storage answered 500"), setup.Remote, "atomic.storage answered 500"},

		// The reasons a failed clone carries, should one arrive as a prefix.
		{"TIMEOUT", status.Error(codes.DeadlineExceeded, "atomicd:TIMEOUT: the clone took too long"), setup.Timeout, "the clone took too long"},
		{"CLONE", status.Error(codes.Internal, "atomicd:CLONE: apply failed"), setup.Clone, "apply failed"},
		{"INTERRUPTED", status.Error(codes.Aborted, "atomicd:INTERRUPTED: the sidecar stopped"), setup.Interrupted, "the sidecar stopped"},

		// A prefix decides, whatever the code.
		{"prefix beats DeadlineExceeded", status.Error(codes.DeadlineExceeded, "atomicd:OFFLINE: request timed out"), setup.Offline, "request timed out"},
		{"unknown reason", status.Error(codes.Unavailable, "atomicd:SOMETHING_NEW: what is this"), setup.Internal, "what is this"},
		{"multi-line text", status.Error(codes.FailedPrecondition, "atomicd:CONFIG: line one\nline two"), setup.Config, "line one\nline two"},

		// Without a prefix.
		{"dial failure", status.Error(codes.Unavailable, "connection error: desc = \"transport: Error while dialing: connection refused\""), setup.Unavailable, "connection error: desc = \"transport: Error while dialing: connection refused\""},
		{"gRPC Unavailable", status.Error(codes.Unavailable, "the sidecar is shutting down"), setup.Unavailable, "the sidecar is shutting down"},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "context deadline exceeded"), setup.Timeout, "context deadline exceeded"},
		{"context deadline", fmt.Errorf("call: %w", context.DeadlineExceeded), setup.Timeout, "call: context deadline exceeded"},
		{"the sidecar's own refusal", status.Error(codes.PermissionDenied, "atomicd: the caller is not the sidecar's user"), setup.Internal, "atomicd: the caller is not the sidecar's user"},
		{"lower-case reason is no prefix", status.Error(codes.Unavailable, "atomicd:offline: down"), setup.Unavailable, "atomicd:offline: down"},
		{"libatomic's prefix is not the sidecar's", status.Error(codes.NotFound, "atomic:NOT_FOUND: remote 'origin' not found"), setup.Internal, "atomic:NOT_FOUND: remote 'origin' not found"},
		{"Internal", status.Error(codes.Internal, "atomicd: the handler panicked"), setup.Internal, "atomicd: the handler panicked"},
		{"not a status", errors.New("something broke"), setup.Internal, "something broke"},

		// URLs lose their userinfo, query and fragment.
		{"redacted", status.Error(codes.Unknown, "atomicd:REMOTE: https://user:pw@acme.atomic.storage/x?token=t answered 500"), setup.Remote, "https://acme.atomic.storage/x answered 500"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := atomicrpc.DecodeSetup("workspaces", tc.err)
			require.Equal(t, "workspaces", e.Op)
			require.Equal(t, tc.reason, e.Reason)
			require.Equal(t, tc.message, e.Message)
			require.Same(t, tc.err, e.Err)

			var se *setup.Error
			require.ErrorAs(t, fmt.Errorf("wrapped: %w", e), &se)
			require.Same(t, e, se)
			require.NotContains(t, e.Error(), "pw")
		})
	}
}

func TestDecodeSetup_nil(t *testing.T) {
	t.Parallel()
	e := atomicrpc.DecodeSetup("setup state", nil)
	require.Equal(t, &setup.Error{Op: "setup state", Reason: setup.Internal}, e)
}
