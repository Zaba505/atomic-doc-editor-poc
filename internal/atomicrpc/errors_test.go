package atomicrpc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// unreadableRemote is the Message of a REMOTE error whose JSON does not
// parse.
const unreadableRemote = "the sidecar reported a remote failure the editor could not read"

// remote is a REMOTE error as libatomic sends it: InvalidArgument, with the
// failure's JSON after the prefix.
func remote(stage, variant, message string) error {
	return status.Error(codes.InvalidArgument, fmt.Sprintf(
		`atomic:REMOTE: {"message":%q,"stage":%q,"url":"https://user:secret@tenant.atomic.storage/workspaces/w/projects/p/code","variant":%q}`,
		message, stage, variant))
}

// TestDecode covers every row of sidecar design §4.4.
func TestDecode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     error
		kind    repo.Kind
		code    string
		message string
	}{
		// Transport.
		{"dial failure", status.Error(codes.Unavailable, "connection error: desc = \"transport: Error while dialing: connection refused\""), repo.Unavailable, "", "connection error: desc = \"transport: Error while dialing: connection refused\""},
		{"gRPC Unavailable", status.Error(codes.Unavailable, "the sidecar is shutting down"), repo.Unavailable, "", "the sidecar is shutting down"},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "context deadline exceeded"), repo.Timeout, "", "context deadline exceeded"},
		{"context deadline", fmt.Errorf("call: %w", context.DeadlineExceeded), repo.Timeout, "", "call: context deadline exceeded"},

		// Repository.
		{"REPOSITORY_NOT_FOUND", status.Error(codes.NotFound, "atomic:REPOSITORY_NOT_FOUND: no Atomic repository at /workspace/doc"), repo.NotRepository, "REPOSITORY_NOT_FOUND", "no Atomic repository at /workspace/doc"},
		{"REPOSITORY lock", status.Error(codes.Internal, "atomic:REPOSITORY: Database already open. Cannot acquire lock."), repo.Locked, "REPOSITORY", "Database already open. Cannot acquire lock."},
		{"REPOSITORY locked", status.Error(codes.Internal, "atomic:REPOSITORY: the repository is locked by another process"), repo.Locked, "REPOSITORY", "the repository is locked by another process"},
		{"REPOSITORY other", status.Error(codes.Internal, "atomic:REPOSITORY: corrupt pristine"), repo.Internal, "REPOSITORY", "corrupt pristine"},
		{"REPOSITORY block is not a lock", status.Error(codes.Internal, "atomic:REPOSITORY: corrupt block in pristine"), repo.Internal, "REPOSITORY", "corrupt block in pristine"},
		{"REPOSITORY clock is not a lock", status.Error(codes.Internal, "atomic:REPOSITORY: clock skew; unlocking failed"), repo.Internal, "REPOSITORY", "clock skew; unlocking failed"},

		// Record.
		{"CHANGE_REJECTED nothing to record", status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: Nothing to record"), repo.NothingToRecord, "CHANGE_REJECTED", "Nothing to record"},
		{"CHANGE_REJECTED conflict markers", status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: refusing to record docs/a.md: it contains conflict markers"), repo.ConflictMarkers, "CHANGE_REJECTED", "refusing to record docs/a.md: it contains conflict markers"},
		{"CHANGE_REJECTED other", status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: something else"), repo.Internal, "CHANGE_REJECTED", "something else"},
		{"VIEW_STALE", status.Error(codes.FailedPrecondition, "atomic:VIEW_STALE: expected merkle does not match"), repo.Stale, "VIEW_STALE", "expected merkle does not match"},

		// Views.
		{"PRECONDITION_FAILED unrecorded changes", status.Error(codes.FailedPrecondition, "atomic:PRECONDITION_FAILED: the working copy has unrecorded changes"), repo.UnrecordedChanges, "PRECONDITION_FAILED", "the working copy has unrecorded changes"},
		{"PRECONDITION_FAILED other", status.Error(codes.FailedPrecondition, "atomic:PRECONDITION_FAILED: something else"), repo.Internal, "PRECONDITION_FAILED", "something else"},
		{"VIEW already exists", status.Error(codes.PermissionDenied, "atomic:VIEW: view 'draft-1' already exists"), repo.ViewExists, "VIEW", "view 'draft-1' already exists"},
		{"VIEW not found", status.Error(codes.PermissionDenied, "atomic:VIEW: view 'draft-1' not found"), repo.ViewNotFound, "VIEW", "view 'draft-1' not found"},
		{"VIEW other", status.Error(codes.PermissionDenied, "atomic:VIEW: not visible"), repo.Internal, "VIEW", "not visible"},
		{"INVALID_ARGUMENT", status.Error(codes.InvalidArgument, "atomic:INVALID_ARGUMENT: name is empty"), repo.InvalidArgument, "INVALID_ARGUMENT", "name is empty"},

		// Remote.
		{"REMOTE authentication failed", remote("advertise", "authentication_failed", "https://tenant.atomic.storage/x"), repo.Auth, "REMOTE", "https://tenant.atomic.storage/x"},
		{"REMOTE authentication failed at connect", remote("connect", "authentication_failed", "u"), repo.Auth, "REMOTE", "u"},
		{"REMOTE connect", remote("connect", "remote_error", "Failed to connect: refused"), repo.Offline, "REMOTE", "Failed to connect: refused"},
		{"REMOTE refused connection at advertise", remote("advertise", "remote_error", "Failed to connect: Failed to connect to remote: https://user:secret@127.0.0.1:1/workspaces/w/projects/p"), repo.Offline, "REMOTE", "Failed to connect: Failed to connect to remote: https://127.0.0.1:1/workspaces/w/projects/p"},
		{"REMOTE other remote_error at advertise", remote("advertise", "remote_error", "Request timed out after 30 seconds"), repo.RemoteRejected, "REMOTE", "Request timed out after 30 seconds"},
		{"REMOTE connect failure text in another variant at advertise", remote("advertise", "missing_dependency", "Failed to connect"), repo.RemoteRejected, "REMOTE", "Failed to connect"},
		{"REMOTE connect failure text at send", remote("send", "remote_error", "Failed to connect: Failed to connect to remote: https://h/x"), repo.RemoteRejected, "REMOTE", "Failed to connect: Failed to connect to remote: https://h/x"},
		{"REMOTE authentication failed with credentials in the url", remote("advertise", "authentication_failed", "https://user:secret@tenant.atomic.storage/x?token=secret#secret"), repo.Auth, "REMOTE", "https://tenant.atomic.storage/x"},
		{"REMOTE conflict", remote("advertise", "conflict", "State mismatch: remote is at A, requested B"), repo.Diverged, "REMOTE", "State mismatch: remote is at A, requested B"},
		{"REMOTE conflict at send", remote("send", "conflict", "State mismatch"), repo.Diverged, "REMOTE", "State mismatch"},
		{"REMOTE verify", remote("verify", "remote_error", "Request timed out after 30 seconds"), repo.PushUnverified, "REMOTE", "Request timed out after 30 seconds"},
		{"REMOTE verify-union", remote("verify-union", "remote_error", "Remote did not advertise pushed view 'main'"), repo.PushUnverified, "REMOTE", "Remote did not advertise pushed view 'main'"},
		{"REMOTE verify-patch", remote("verify-patch", "conflict", "Remote view 'main' does not contain proposed patch X"), repo.PushUnverified, "REMOTE", "Remote view 'main' does not contain proposed patch X"},
		{"REMOTE not found", remote("advertise", "remote_error", "Remote returned 'not found' for the project."), repo.RemoteNotFound, "REMOTE", "Remote returned 'not found' for the project."},
		{"REMOTE other remote_error", remote("send", "remote_error", "Change too large for server"), repo.RemoteRejected, "REMOTE", "Change too large for server"},
		{"REMOTE other variant", remote("send", "missing_dependency", "3 dependencies"), repo.RemoteRejected, "REMOTE", "3 dependencies"},
		{"REMOTE JSON that does not parse", status.Error(codes.InvalidArgument, "atomic:REMOTE: {not json"), repo.RemoteRejected, "REMOTE", unreadableRemote},
		{"REMOTE without JSON", status.Error(codes.InvalidArgument, "atomic:REMOTE: plain text"), repo.RemoteRejected, "REMOTE", unreadableRemote},
		{"REMOTE truncated JSON with a url", status.Error(codes.InvalidArgument, `atomic:REMOTE: {"stage":"send","url":"https://u:secret@h/x"`), repo.RemoteRejected, "REMOTE", unreadableRemote},
		{"REMOTE mistyped JSON with a url", status.Error(codes.InvalidArgument, `atomic:REMOTE: {"stage":1,"url":"https://u:secret@h/x"}`), repo.RemoteRejected, "REMOTE", unreadableRemote},
		{"REMOTE under Unavailable", status.Error(codes.Unavailable, `atomic:REMOTE: {"stage":"send","variant":"remote_error","url":"https://u:secret@h/x","message":"gone"}`), repo.Unavailable, "REMOTE", "gone"},
		{"REMOTE under Unauthenticated", status.Error(codes.Unauthenticated, `atomic:REMOTE: {"stage":"send","variant":"x","url":"https://u:secret@h/x","message":"denied"}`), repo.Auth, "REMOTE", "denied"},
		{"NOT_FOUND remote origin", status.Error(codes.NotFound, "atomic:NOT_FOUND: remote 'origin' not found"), repo.RemoteNotConfigured, "NOT_FOUND", "remote 'origin' not found"},
		{"NOT_FOUND other", status.Error(codes.NotFound, "atomic:NOT_FOUND: session not found"), repo.Internal, "NOT_FOUND", "session not found"},
		{"gRPC Unauthenticated", status.Error(codes.Unauthenticated, "authentication failed for origin"), repo.Auth, "", "authentication failed for origin"},

		// The sidecar's own refusals.
		{"sidecar PERMISSION_DENIED", status.Error(codes.PermissionDenied, "atomicd: the method is not served"), repo.Internal, "", "atomicd: the method is not served"},
		{"sidecar FAILED_PRECONDITION", status.Error(codes.FailedPrecondition, "atomicd: x-atomic-contract-version must be 2"), repo.Internal, "", "atomicd: x-atomic-contract-version must be 2"},

		// Anything else.
		{"INTERNAL", status.Error(codes.Internal, "atomic:INTERNAL: bug"), repo.Internal, "INTERNAL", "bug"},
		{"INTERNAL naming a URL with credentials", status.Error(codes.Internal, "atomic:INTERNAL: fetching https://u:secret@h/x?t=secret failed"), repo.Internal, "INTERNAL", "fetching https://h/x failed"},
		{"panic caught by the sidecar", status.Error(codes.Internal, "atomicd: the handler panicked"), repo.Internal, "", "atomicd: the handler panicked"},
		{"Unimplemented", status.Error(codes.Unimplemented, "unknown method"), repo.Internal, "", "unknown method"},
		{"Canceled", status.Error(codes.Canceled, "context canceled"), repo.Internal, "", "context canceled"},
		{"not a status", errors.New("boom"), repo.Internal, "", "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := atomicrpc.Decode("push", tt.err)
			require.NotNil(t, got)
			require.Equal(t, "push", got.Op)
			require.Equal(t, tt.kind, got.Kind)
			require.Equal(t, tt.code, got.Code)
			require.Equal(t, tt.message, got.Message)
			require.Empty(t, got.Stages)
			require.Empty(t, got.Hint)
			require.Zero(t, got.Exit)
			if tt.code == "REMOTE" {
				// Nothing of the raw text survives, the cause included.
				require.Equal(t, status.Code(tt.err), status.Code(got.Err))
				require.Equal(t, "atomic:REMOTE: "+tt.message, status.Convert(got.Err).Message())
				require.NotContains(t, fmt.Sprintf("%v %+v", got, got.Err), "secret")
				require.NotContains(t, fmt.Sprint(errors.Unwrap(got)), "secret")
			} else {
				require.Same(t, tt.err, got.Err)
			}
			require.NotContains(t, got.Message, "secret", "the REMOTE JSON's url is dropped")
		})
	}
}

// TestDecode_redactsURLsInMessage shows that no URL in a REMOTE error's
// message keeps its userinfo, query or fragment, in Message, Error() or the
// cause. Message is what the error page shows.
func TestDecode_redactsURLsInMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, message, want string
	}{
		{"name and password", "Failed to connect to remote: https://user:secret@h:8443/workspaces/w/projects/p", "Failed to connect to remote: https://h:8443/workspaces/w/projects/p"},
		{"password only", "at https://:secret@h/x.", "at https://h/x."},
		{"name only", "at https://secret@h/x", "at https://h/x"},
		{"password with a slash", "at https://user:se/cret@h/x", "at https://h/x"},
		{"password with an at sign", "at https://user:se@cret@h/x", "at https://h/x"},
		{"password with a question mark", "at https://user:se?cret@h/x", "at https://h/x"},
		{"password with a hash", "at https://user:se#cret@h/x", "at https://h/x"},
		{"query and fragment", "at https://h/x?token=secret#secret", "at https://h/x"},
		{"two URLs", "https://a:secret@h/x then http://b:secret@g/y", "https://h/x then http://g/y"},
		{"quoted", `remote "https://u:secret@h/x" refused`, `remote "https://h/x" refused`},
		{"no URL", "Remote returned 'not found' for the project.", "Remote returned 'not found' for the project."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := atomicrpc.Decode("push", remote("send", "remote_error", tt.message))
			require.Equal(t, tt.want, got.Message)
			require.NotContains(t, got.Message, "secret")
			require.NotContains(t, got.Error(), "secret")
			require.NotContains(t, fmt.Sprintf("%v %+v", got, got.Err), "secret")
		})
	}
}

// TestDecode_hidesTheRemotesUserinfo shows that the userinfo of the REMOTE
// JSON's url never reaches Message, even where the message's copy of the URL
// has a quote or a space in its userinfo, which ends the URL before its '@'.
func TestDecode_hidesTheRemotesUserinfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, url, message, want string
	}{
		{"quote in the password", "https://user:pa'secret@h/x", "Failed to connect to remote: https://user:pa'secret@h/x", "Failed to connect to remote: https://h/x"},
		{"space in the password", "https://user:pa secret@h/x", "Failed to connect to remote: https://user:pa secret@h/x", "Failed to connect to remote: https://h/x"},
		{"double quote in the password", `https://user:pa"secret@h/x`, `Failed to connect to remote: https://user:pa"secret@h/x`, "Failed to connect to remote: https://h/x"},
		{"password alone", "https://user:secret@h/x", "Failed to connect: the password secret was refused", "Failed to connect: the password *** was refused"},
		{"url without userinfo", "https://h/x", "Failed to connect to remote: https://h/x", "Failed to connect to remote: https://h/x"},
		{"url that is not a URL", "h", "Failed to connect: h", "Failed to connect: h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(map[string]string{"stage": "advertise", "variant": "remote_error", "url": tt.url, "message": tt.message})
			require.NoError(t, err)
			got := atomicrpc.Decode("push", status.Error(codes.InvalidArgument, "atomic:REMOTE: "+string(b)))
			require.Equal(t, repo.Offline, got.Kind)
			require.Equal(t, tt.want, got.Message)
			require.NotContains(t, got.Message, "secret")
			require.NotContains(t, got.Error(), "secret")
			require.NotContains(t, fmt.Sprintf("%v %+v", got, got.Err), "secret")
		})
	}
}

// TestDecode_malformed shows that the decoder never panics, and always
// classifies, whatever the message.
func TestDecode_malformed(t *testing.T) {
	t.Parallel()
	messages := []string{
		"",
		"atomic:",
		"atomic::",
		"atomic:REMOTE:",
		"atomic:REMOTE: ",
		"atomic:REMOTE: null",
		"atomic:REMOTE: []",
		"atomic:REMOTE: 42",
		`atomic:REMOTE: {"stage":1,"variant":[],"message":{}}`,
		`atomic:REMOTE: {"stage":"connect"`,
		"atomic:lowercase: text",
		"atomic:VIEW",
		"ATOMIC:VIEW: shouted",
		" atomic:VIEW: leading space",
		"atomic:VIEW:no space",
		"atomic:VIEW: line one\nline two",
		"\xff\xfe invalid utf-8",
		"atomic:REMOTE: \x00",
	}
	for _, code := range []codes.Code{codes.Unknown, codes.InvalidArgument, codes.PermissionDenied, codes.FailedPrecondition, codes.NotFound, codes.Internal} {
		for _, msg := range messages {
			got := atomicrpc.Decode("status", status.Error(code, msg))
			require.NotNil(t, got)
			require.Equal(t, "status", got.Op)
			require.NotZero(t, got.Kind)
		}
	}
	require.Equal(t, repo.Internal, atomicrpc.Decode("status", nil).Kind)
}

func FuzzDecode(f *testing.F) {
	f.Add(uint32(codes.InvalidArgument), `atomic:REMOTE: {"stage":"connect","variant":"remote_error","url":"u","message":"m"}`)
	f.Add(uint32(codes.PermissionDenied), "atomic:VIEW: view 'x' not found")
	f.Add(uint32(codes.Internal), "atomic:REPOSITORY: Database already open. Cannot acquire lock.")
	f.Add(uint32(codes.FailedPrecondition), "atomicd: refused")
	f.Add(uint32(99), "atomic:")
	f.Fuzz(func(t *testing.T, code uint32, msg string) {
		got := atomicrpc.Decode("status", status.Error(codes.Code(code), msg))
		require.NotNil(t, got)
		require.Equal(t, "status", got.Op)
		require.NotZero(t, got.Kind)
	})
}
