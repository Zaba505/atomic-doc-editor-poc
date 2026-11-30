package repo_test

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// exitErrorFor builds the *atomiccli.ExitError that atomiccli.Client returns
// for a non-zero exit of res.
func exitErrorFor(sub []string, res atomiccli.Result) *atomiccli.ExitError {
	return &atomiccli.ExitError{
		Sub:    sub,
		Code:   res.ExitCode,
		Stdout: string(res.Stdout),
		Stderr: string(res.Stderr),
	}
}

// classifyCase is one row of TestClassify: either a golden sample or a
// constructed Result and runner error.
type classifyCase struct {
	name   string // the sample's name, or a description of a constructed row
	sample bool
	res    atomiccli.Result
	runErr error
	want   repo.Kind
	exit   int
	is     error // an error errors.Is must find; nil for none
}

func sampleCase(t *testing.T, name string, want repo.Kind) classifyCase {
	t.Helper()
	res := golden(t, name)
	return classifyCase{
		name:   name,
		sample: true,
		res:    res,
		runErr: exitErrorFor([]string{"op"}, res),
		want:   want,
		exit:   res.ExitCode,
	}
}

func classifyCases(t *testing.T) []classifyCase {
	t.Helper()
	samples := []struct {
		name string
		want repo.Kind
	}{
		{"status-moved", repo.MovedWorkingCopy},
		{"log-moved", repo.MovedWorkingCopy},
		{"status-locked", repo.Locked},
		{"log-locked", repo.Locked},
		{"record-identity-missing", repo.IdentityMissing},
		{"identity-show-missing", repo.IdentityMissing},
		{"push-bad-identity", repo.IdentityMissing},
		{"record-nothing", repo.NothingToRecord},
		{"record-conflict-markers", repo.ConflictMarkers},
		{"view-switch-unrecorded", repo.UnrecordedChanges},
		{"view-create-exists", repo.ViewExists},
		{"view-switch-not-found", repo.ViewNotFound},
		{"view-create-too-long", repo.InvalidArgument},
		{"view-create-invalid", repo.InvalidArgument},
		{"parse-unknown-arg", repo.InvalidArgument},
		{"status-not-repository", repo.NotRepository},
		{"clone-target-exists", repo.TargetExists},
		{"synthetic/push-diverged", repo.Diverged},
		{"synthetic/push-identity-mismatch", repo.Diverged},
		{"synthetic/push-missing-patch", repo.PushUnverified},
		{"synthetic/push-verify-failed", repo.PushUnverified},
		{"push-no-origin", repo.RemoteNotConfigured},
		{"push-http-401", repo.Auth},
		{"clone-http-401", repo.Auth},
		{"push-http-404", repo.RemoteNotFound},
		{"clone-http-404", repo.RemoteNotFound},
		{"view-list-remote-http-404", repo.RemoteNotFound},
		{"push-closed-port", repo.Offline},
		{"clone-closed-port", repo.Offline},
		{"view-list-remote-closed-port", repo.Offline},
		{"push-http-409", repo.RemoteRejected},
		{"push-http-413", repo.RemoteRejected},
		{"log-view-not-found", repo.Internal},
		{"add-panic", repo.Panic},
	}

	cases := make([]classifyCase, 0, len(samples)+6)
	for _, s := range samples {
		cases = append(cases, sampleCase(t, s.name, s.want))
	}

	conflict := atomiccli.Result{Stderr: []byte("✓ Connected\n✗ Conflict: something else\n"), ExitCode: 3}
	exit5 := atomiccli.Result{Stderr: []byte("✗ something new\n"), ExitCode: 5}
	cases = append(cases,
		classifyCase{
			name:   "constructed: rule 1, start error wrapping fs.ErrNotExist",
			runErr: fmt.Errorf("start: %w", &fs.PathError{Op: "fork/exec", Path: "/usr/bin/atomic", Err: fs.ErrNotExist}),
			want:   repo.CLIMissing,
			exit:   -1,
			is:     fs.ErrNotExist,
		},
		classifyCase{
			name:   "constructed: rule 2, context.DeadlineExceeded",
			runErr: fmt.Errorf("run: %w", context.DeadlineExceeded),
			want:   repo.Timeout,
			exit:   -1,
			is:     context.DeadlineExceeded,
		},
		classifyCase{
			name:   "constructed: context.Canceled",
			runErr: fmt.Errorf("run: %w", context.Canceled),
			want:   repo.Internal,
			exit:   -1,
			is:     context.Canceled,
		},
		classifyCase{
			name:   "constructed: atomiccli.ErrOutputLimit",
			runErr: fmt.Errorf("%w: stderr is longer than 10 bytes", atomiccli.ErrOutputLimit),
			want:   repo.Internal,
			exit:   -1,
			is:     atomiccli.ErrOutputLimit,
		},
		classifyCase{
			name:   "constructed: atomiccli.ErrInvalidCmd",
			runErr: fmt.Errorf("%w: dir must be an absolute path", atomiccli.ErrInvalidCmd),
			want:   repo.Internal,
			exit:   -1,
			is:     atomiccli.ErrInvalidCmd,
		},
		classifyCase{
			name:   "constructed: rule 16, exit 3 with an unknown conflict",
			res:    conflict,
			runErr: exitErrorFor([]string{"push"}, conflict),
			want:   repo.Conflict,
			exit:   3,
		},
		classifyCase{
			name:   "constructed: rule 24, exit 5",
			res:    exit5,
			runErr: exitErrorFor([]string{"push"}, exit5),
			want:   repo.Internal,
			exit:   5,
		},
	)
	// Every text of rules 14 and 15, each alone on the line, so a typo in
	// any one of them fails a row.
	constructed := []struct {
		name   string
		stderr string
		exit   int
		want   repo.Kind
	}{
		{"rule 14: different identity", "✗ Conflict: View 'v' exists on the remote with a different identity\n", 3, repo.Diverged},
		{"rule 14: has diverged", "✗ Conflict: View 'v' has diverged\n", 3, repo.Diverged},
		{"rule 14: not a prefix", "✗ Conflict: View 'v': remote log is not a prefix of local log\n", 3, repo.Diverged},
		{"rule 14: longer", "✗ Conflict: View 'v': remote log (2 changes) is longer than local log (1 changes)\n", 3, repo.Diverged},
		{"rule 14: differs", "✗ Conflict: View 'v': view scope differs: local 'a' vs remote 'b'\n", 3, repo.Diverged},
		{"rule 15 at exit 3: missing patch", "✗ Conflict: Remote view 'v' does not contain proposed patch X\n", 3, repo.PushUnverified},
		{"rule 15 at exit 3: verification failed", "✗ Push landed, but remote verification failed\n✗ Conflict: x\n", 3, repo.PushUnverified},
		{"rule 15 at exit 3: union incomplete", "✗ Push landed, but remote union is incomplete\n✗ Conflict: x\n", 3, repo.PushUnverified},
		{"rule 15 at exit 4: missing patch", "✗ Remote operation failed: Remote view 'v' does not contain proposed patch X\n", 4, repo.PushUnverified},
		{"rule 15 at exit 4: verification failed", "✗ Push landed, but remote verification failed\n✗ Remote operation failed: Failed to connect: x\n", 4, repo.PushUnverified},
		{"rule 15 at exit 4: union incomplete", "✗ Push landed, but remote union is incomplete\n✗ Remote operation failed: x\n", 4, repo.PushUnverified},
		{"rule 17: another remote's name", "✗ Remote 'upstream' not found\n", 4, repo.RemoteNotConfigured},
		{"rule 19: remote returned not found", "✗ Remote operation failed: Remote returned 'not found'\n", 4, repo.RemoteNotFound},
		{"unmatched exit 1 is Internal", "✗ atomic:REPOSITORY: whatever\n", 1, repo.Internal},
		{"exit 1 without a code is Internal", "✗ Nothing to record: working copy is clean\n", 1, repo.Internal},
	}
	for _, c := range constructed {
		res := atomiccli.Result{Stderr: []byte(c.stderr), ExitCode: c.exit}
		cases = append(cases, classifyCase{
			name:   "constructed: " + c.name,
			res:    res,
			runErr: exitErrorFor([]string{"push"}, res),
			want:   c.want,
			exit:   c.exit,
		})
	}
	return cases
}

func TestClassify(t *testing.T) {
	t.Parallel()
	for _, tc := range classifyCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := repo.Classify("op", tc.res, tc.runErr)
			require.NotNil(t, got)
			require.Equal(t, tc.want, got.Kind, "Kind: got %s, want %s; message %q, stages %q", got.Kind, tc.want, got.Message, got.Stages)
			require.Equal(t, "op", got.Op)
			require.Equal(t, tc.exit, got.Exit)
			require.Same(t, tc.runErr, got.Err)

			// Redaction: Error() is logged, so it holds none of atomic's text.
			msg := got.Error()
			if got.Message != "" {
				require.NotContains(t, msg, got.Message)
			}
			for _, s := range got.Stages {
				if s != "" {
					require.NotContains(t, msg, s)
				}
			}
			if got.Hint != "" {
				require.NotContains(t, msg, got.Hint)
			}

			if tc.sample {
				var exitErr *atomiccli.ExitError
				require.ErrorAs(t, got, &exitErr)
				require.Same(t, tc.runErr, exitErr)
			}
			if tc.is != nil {
				require.ErrorIs(t, got, tc.is)
			}
		})
	}
}

func TestClassify_nilError(t *testing.T) {
	t.Parallel()
	require.Nil(t, repo.Classify("status", atomiccli.Result{Stderr: []byte("✗ ignored\n"), ExitCode: 3}, nil))
}

func TestClassify_fields(t *testing.T) {
	t.Parallel()

	t.Run("push-closed-port", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "push-closed-port")
		got := repo.Classify("push", res, exitErrorFor([]string{"push"}, res))
		require.Equal(t, []string{"Failed to fetch remote metadata"}, got.Stages)
		require.True(t, strings.HasPrefix(got.Message, "Remote operation failed: Failed to connect"), "message %q", got.Message)
		require.Empty(t, got.Hint)
		require.Empty(t, got.Code)
	})

	t.Run("record-nothing code", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "record-nothing")
		got := repo.Classify("record", res, exitErrorFor([]string{"record"}, res))
		require.Equal(t, "CHANGE_REJECTED", got.Code)
		require.Equal(t, "atomic:CHANGE_REJECTED: Nothing to record: working copy is clean", got.Message)
		require.Empty(t, got.Stages)
	})

	t.Run("log-view-not-found code", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "log-view-not-found")
		got := repo.Classify("log", res, exitErrorFor([]string{"log"}, res))
		require.Equal(t, "REPOSITORY", got.Code)
		require.Equal(t, "Internal error: atomic:REPOSITORY: View not found: nosuch", got.Message)
	})

	t.Run("parse-unknown-arg block", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "parse-unknown-arg")
		got := repo.Classify("view create", res, exitErrorFor([]string{"view", "create"}, res))
		require.Equal(t, strings.Join([]string{
			"error: unknown-arg",
			"cmd: atomic view create",
			"got: --bogus",
			"usage: atomic view create [OPTIONS] [NAME]",
			"suggestion: to pass '--bogus' as a value, use '-- --bogus'",
			"help: atomic view create --help",
		}, "\n"), got.Message)
		require.Empty(t, got.Stages)
		require.Empty(t, got.Code)
	})

	t.Run("hints", func(t *testing.T) {
		t.Parallel()
		hints := map[string]string{
			"clone-target-exists":   "The directory is already an Atomic repository. Use 'atomic status' to see its state.",
			"identity-show-missing": "Run 'atomic identity list' to see available identities, or 'atomic identity new <name>' to create one.",
		}
		for name, want := range hints {
			res := golden(t, name)
			got := repo.Classify("op", res, exitErrorFor([]string{"op"}, res))
			require.Equal(t, want, got.Hint, "sample %s", name)
		}
	})

	t.Run("the message is the last ✗ line", func(t *testing.T) {
		t.Parallel()
		var checked int
		for name, s := range loadGoldenIndex(t).Samples {
			if s.Exit == 0 {
				continue
			}
			res := golden(t, name)
			var fails []string
			for _, line := range strings.Split(string(res.Stderr), "\n") {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "✗"); ok {
					fails = append(fails, strings.TrimSpace(rest))
				}
			}
			if len(fails) < 2 {
				continue
			}
			checked++
			got := repo.Classify("op", res, exitErrorFor([]string{"op"}, res))
			require.Equal(t, fails[len(fails)-1], got.Message, "sample %s", name)
			require.Equal(t, fails[:len(fails)-1], got.Stages, "sample %s", name)
		}
		require.NotZero(t, checked)
	})
}

func TestParseStderr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		stderr  string
		exit    int
		message string
		stages  []string
		hint    string
	}{
		{
			name:   "empty",
			stderr: "",
			exit:   3,
		},
		{
			name:    "one ✗ line",
			stderr:  "✗ Database already open. Cannot acquire lock.\n",
			exit:    3,
			message: "Database already open. Cannot acquire lock.",
			stages:  []string{},
		},
		{
			name:    "stages in order, ✓ and ⚠ ignored, leading whitespace allowed",
			stderr:  "✓ Connected\n  ✗ first\n⚠ careful\n\t✗  second  \n✗ last\n",
			exit:    4,
			message: "last",
			stages:  []string{"first", "second"},
		},
		{
			name:    "the first Hint line wins",
			stderr:  "✗ boom\n\n  Hint:  do this  \nHint: not this\n",
			exit:    3,
			message: "boom",
			stages:  []string{},
			hint:    "do this",
		},
		{
			name:    "leading Unicode whitespace before the glyph",
			stderr:  "\u00a0✗ boom\n",
			exit:    3,
			message: "boom",
			stages:  []string{},
		},
		{
			name:    "exit 2 with no ✗ line is the parser's block",
			stderr:  "\nerror: unknown-arg\ngot: --bogus\nusage: atomic x\n\n",
			exit:    2,
			message: "error: unknown-arg\ngot: --bogus\nusage: atomic x",
		},
		{
			name:    "exit 2 with a ✗ line uses the ✗ line",
			stderr:  "✗ Invalid argument: View name cannot contain '/'\n\nHint: Run 'atomic <command> --help' for usage information.\n",
			exit:    2,
			message: "Invalid argument: View name cannot contain '/'",
			stages:  []string{},
			hint:    "Run 'atomic <command> --help' for usage information.",
		},
		{
			name:   "no ✗ line at another exit has no message",
			stderr: "thread 'main' panicked at x.rs:1:1:\nboom\n",
			exit:   134,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			message, stages, hint := repo.ParseStderr([]byte(tc.stderr), tc.exit)
			require.Equal(t, tc.message, message)
			if tc.stages == nil {
				require.Empty(t, stages)
			} else {
				require.Equal(t, tc.stages, stages)
			}
			require.Equal(t, tc.hint, hint)
		})
	}
}

func TestClassify_unwrapsThroughWrapping(t *testing.T) {
	t.Parallel()
	res := golden(t, "status-locked")
	ee := exitErrorFor([]string{"status"}, res)
	got := repo.Classify("status", res, fmt.Errorf("status: %w", ee))
	require.Equal(t, repo.Locked, got.Kind)
	require.Equal(t, 3, got.Exit)

	var re *repo.Error
	require.ErrorAs(t, fmt.Errorf("x: %w", got), &re)
	require.Same(t, got, re)
}
