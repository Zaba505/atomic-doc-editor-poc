package atomicrpc_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// pushing is a fake whose PushChanges answers res.
func pushing(res *atomicpb.PushChangesResponse) fakes {
	return fakes{sync: fakeSync{push: func(context.Context, *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
		return res, nil
	}}}
}

// pushFailing is a fake whose PushChanges fails with err.
func pushFailing(err error) fakes {
	return fakes{sync: fakeSync{push: func(context.Context, *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
		return nil, err
	}}}
}

// pushOrigin is a valid push of main to origin.
func pushOrigin() repo.PushRequest {
	return repo.PushRequest{Remote: "origin", View: "main", RequestTimeout: 90 * time.Second}
}

// viewReports is a report entry per noop value.
func viewReports(noops ...bool) []*atomicpb.PushViewReport {
	views := make([]*atomicpb.PushViewReport, 0, len(noops))
	for _, noop := range noops {
		views = append(views, &atomicpb.PushViewReport{RemoteName: "main", Noop: noop})
	}
	return views
}

func TestRepo_Push(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{
		PushedChanges: 3,
		Report:        &atomicpb.PushReport{RemoteName: "origin", Views: viewReports(false), TotalStored: 3, ViewsDeclared: 1},
	}))

	req := pushOrigin()
	req.Identity = "someone else"
	got, err := r.Push(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, repo.PushResult{UpToDate: false, Summary: "Push complete: 3 changes stored, 1 views declared"}, got)

	c := s.next(t)
	require.Equal(t, "/atomic.SyncService/PushChanges", c.method)
	require.Equal(t, []string{"2"}, c.versions)
	require.False(t, c.hasDeadline, "the client sets no deadline of its own")
	want := &atomicpb.PushChangesRequest{
		Repository:  testRef(),
		Meta:        &atomicpb.RequestMeta{RequestId: testRequestID},
		Remote:      "origin",
		FromView:    proto.String("main"),
		ToView:      proto.String("main"),
		TimeoutSecs: 90,
	}
	require.True(t, proto.Equal(want, c.req), "sent %v", c.req)

	// SD4 and SD6: the sidecar resolves the target and the credentials.
	sent := c.req.(*atomicpb.PushChangesRequest)
	require.Empty(t, sent.AuthHeaders, "auth_headers is never sent")
	require.Nil(t, sent.RemoteUrl, "remote_url is never sent")
	require.False(t, sent.Insecure, "insecure is never sent")
	require.False(t, sent.All, "all is never sent")
	require.Nil(t, sent.Identity, "identity is never sent, whatever the request names")
	require.False(t, sent.DryRun)
	require.False(t, sent.Force)
	require.Empty(t, sent.Views)
	require.Nil(t, sent.Expected)
	require.Regexp(t, uuidV4, sent.GetMeta().GetRequestId())
	requireNoCall(t, s)
}

func TestRepo_Push_sendsTheRemoteAndViewGiven(t *testing.T) {
	t.Parallel()
	s, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{}))
	_, err := r.Push(t.Context(), repo.PushRequest{Remote: "backup", View: "draft-2", RequestTimeout: time.Second})
	require.NoError(t, err)

	sent := s.next(t).req.(*atomicpb.PushChangesRequest)
	require.Equal(t, "backup", sent.GetRemote())
	require.Equal(t, "draft-2", sent.GetFromView())
	require.Equal(t, "draft-2", sent.GetToView())
}

func TestRepo_Push_timeoutIsWholeSecondsRoundedUp(t *testing.T) {
	t.Parallel()
	tests := []struct {
		timeout time.Duration
		secs    uint64
	}{
		{time.Nanosecond, 1},
		{time.Second, 1},
		{time.Second + time.Nanosecond, 2},
		{1500 * time.Millisecond, 2},
		{90 * time.Second, 90},
		{5 * time.Minute, 300},
	}
	for _, tt := range tests {
		t.Run(tt.timeout.String(), func(t *testing.T) {
			t.Parallel()
			s, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{}))
			req := pushOrigin()
			req.RequestTimeout = tt.timeout
			_, err := r.Push(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, tt.secs, s.next(t).req.(*atomicpb.PushChangesRequest).GetTimeoutSecs())
		})
	}
}

func TestRepo_Push_refuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  repo.PushRequest
	}{
		{"an empty remote", repo.PushRequest{View: "main", RequestTimeout: time.Minute}},
		{"an empty view", repo.PushRequest{Remote: "origin", RequestTimeout: time.Minute}},
		{"a zero timeout", repo.PushRequest{Remote: "origin", View: "main"}},
		{"a negative timeout", repo.PushRequest{Remote: "origin", View: "main", RequestTimeout: -time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{}))
			got, err := r.Push(t.Context(), tt.req)
			re := requireRepoError(t, err, "push", repo.InvalidArgument)
			require.NotEmpty(t, re.Message)
			require.Zero(t, got)
			requireNoCall(t, s)
		})
	}
}

func TestRepo_Push_randomSourceThatFailsSendsNothing(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	f := pushing(&atomicpb.PushChangesResponse{})
	f.daemon.resolve = resolved("/workspace/doc", "main")
	s := serve(t, f)
	c, err := atomicrpc.New(s.dial(t), io.MultiReader(bytes.NewReader([]byte{1, 2, 3}), failingReader{boom}))
	require.NoError(t, err)
	r, err := c.Resolve(t.Context(), "/workspace/doc")
	require.NoError(t, err)
	s.next(t)

	got, err := r.Push(t.Context(), pushOrigin())
	requireRepoError(t, err, "push", repo.Internal)
	require.ErrorIs(t, err, boom)
	require.Zero(t, got)
	requireNoCall(t, s)
}

func TestRepo_Push_result(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		res  *atomicpb.PushChangesResponse
		want repo.PushResult
	}{
		{
			name: "every view noop is up to date",
			res: &atomicpb.PushChangesResponse{Report: &atomicpb.PushReport{
				Views: viewReports(true, true, true),
			}},
			want: repo.PushResult{UpToDate: true, Summary: "Push complete: 0 changes stored, 0 views declared"},
		},
		{
			name: "one view that is not noop is not up to date",
			res: &atomicpb.PushChangesResponse{PushedChanges: 2, Report: &atomicpb.PushReport{
				Views: viewReports(true, false, true), TotalStored: 2, ViewsDeclared: 1,
			}},
			want: repo.PushResult{UpToDate: false, Summary: "Push complete: 2 changes stored, 1 views declared"},
		},
		{
			name: "a report with no views is not up to date",
			res: &atomicpb.PushChangesResponse{Report: &atomicpb.PushReport{
				TotalStored: 4, ViewsDeclared: 2,
			}},
			want: repo.PushResult{UpToDate: false, Summary: "Push complete: 4 changes stored, 2 views declared"},
		},
		{
			name: "the summary reads the report, not pushed_changes",
			res: &atomicpb.PushChangesResponse{PushedChanges: 99, Report: &atomicpb.PushReport{
				Views: viewReports(false), TotalStored: 5, ViewsDeclared: 3,
			}},
			want: repo.PushResult{UpToDate: false, Summary: "Push complete: 5 changes stored, 3 views declared"},
		},
		{
			name: "an unset report is not up to date, and summarises pushed_changes",
			res:  &atomicpb.PushChangesResponse{PushedChanges: 7},
			want: repo.PushResult{UpToDate: false, Summary: "Push complete: 7 changes stored"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, pushing(tt.res))
			got, err := r.Push(t.Context(), pushOrigin())
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRepo_Push_conflictInASuccessIsDiverged(t *testing.T) {
	t.Parallel()
	for name, report := range map[string]*atomicpb.PushReport{
		"without a report": nil,
		"beside a report":  {Views: viewReports(true), TotalStored: 1, ViewsDeclared: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{
				Report: report,
				Conflict: &atomicpb.PushConflict{
					View:        "main",
					Description: "view 'main' has diverged from the remote",
					Local:       &atomicpb.ManifestState{View: "main", State: "AAAA", ChangeCount: 3},
					Remote:      &atomicpb.ManifestState{View: "main", State: "BBBB", ChangeCount: 4},
				},
			}))
			got, err := r.Push(t.Context(), pushOrigin())
			re := requireRepoError(t, err, "push", repo.Diverged)
			require.Equal(t, "view 'main' has diverged from the remote", re.Message)
			require.Empty(t, re.Code)
			require.Zero(t, got)
		})
	}
}

func TestRepo_Push_conflictWithoutADescriptionNamesTheView(t *testing.T) {
	t.Parallel()
	_, r := openRepo(t, pushing(&atomicpb.PushChangesResponse{
		Conflict: &atomicpb.PushConflict{View: "draft-2"},
	}))
	got, err := r.Push(t.Context(), pushOrigin())
	re := requireRepoError(t, err, "push", repo.Diverged)
	require.Equal(t, `view "draft-2" has diverged from the remote`, re.Message)
	require.Zero(t, got)
}

func TestRepo_Push_errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     error
		kind    repo.Kind
		code    string
		message string
	}{
		{"REMOTE authentication_failed", remote("advertise", "authentication_failed", "the token was refused"), repo.Auth, "REMOTE", "the token was refused"},
		{"REMOTE stage connect", remote("connect", "remote_error", "Failed to connect: refused"), repo.Offline, "REMOTE", "Failed to connect: refused"},
		{"REMOTE variant conflict", remote("advertise", "conflict", "State mismatch"), repo.Diverged, "REMOTE", "State mismatch"},
		{"REMOTE stage verify", remote("verify", "remote_error", "Request timed out after 30 seconds"), repo.PushUnverified, "REMOTE", "Request timed out after 30 seconds"},
		{"REMOTE remote_error not found", remote("advertise", "remote_error", "Remote returned 'not found' for the project."), repo.RemoteNotFound, "REMOTE", "Remote returned 'not found' for the project."},
		{"REMOTE other", remote("send", "remote_error", "Change too large for server"), repo.RemoteRejected, "REMOTE", "Change too large for server"},
		{"NOT_FOUND remote origin", status.Error(codes.NotFound, "atomic:NOT_FOUND: remote 'origin' not found"), repo.RemoteNotConfigured, "NOT_FOUND", "remote 'origin' not found"},
		{"gRPC Unauthenticated", status.Error(codes.Unauthenticated, "no usable key for origin"), repo.Auth, "", "no usable key for origin"},
		{"sidecar PERMISSION_DENIED", status.Error(codes.PermissionDenied, "atomicd: remote_url is not accepted"), repo.Internal, "", "atomicd: remote_url is not accepted"},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "context deadline exceeded"), repo.Timeout, "", "context deadline exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, r := openRepo(t, pushFailing(tt.err))
			got, err := r.Push(t.Context(), pushOrigin())
			re := requireRepoError(t, err, "push", tt.kind)
			require.Equal(t, tt.code, re.Code)
			require.Equal(t, tt.message, re.Message)
			require.NotContains(t, re.Error(), "secret")
			require.Empty(t, re.Stages)
			require.Empty(t, re.Hint)
			require.Zero(t, re.Exit)
			require.Zero(t, got)
		})
	}
}

func TestRepo_Push_deadlineFromTheContextIsTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s, r := openRepo(t, fakes{sync: fakeSync{push: func(ctx context.Context, _ *atomicpb.PushChangesRequest) (*atomicpb.PushChangesResponse, error) {
		// Blocks until the client goes away.
		select {
		case <-ctx.Done():
		case <-release:
		}
		return &atomicpb.PushChangesResponse{}, nil
	}}})

	ctx := newExpiringContext(t.Context())
	type outcome struct {
		res repo.PushResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := r.Push(ctx, pushOrigin())
		done <- outcome{res, err}
	}()

	// The server has the call, and is blocking on it. A push that returns
	// before reaching the server fails the test rather than hanging it.
	select {
	case c := <-s.calls:
		require.Equal(t, "/atomic.SyncService/PushChanges", c.method)
		require.False(t, c.hasDeadline)
	case o := <-done:
		require.FailNow(t, "the push returned before the server had the call", "%v", o.err)
	}
	ctx.expire()

	o := <-done
	requireRepoError(t, o.err, "push", repo.Timeout)
	require.Zero(t, o.res)
}
