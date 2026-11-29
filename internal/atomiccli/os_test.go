package atomiccli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// The helper-process pattern: OSRunner's tests run this test binary again as
// the child, and the child's behaviour is chosen by this flag. It is a flag
// rather than an environment variable so that the environment tests can
// control the child's environment completely.
var helperMode = flag.String("atomiccli.helper", "", "run as an OSRunner test child in this mode")

func TestMain(m *testing.M) {
	flag.Parse()
	if *helperMode != "" {
		os.Exit(runHelper(*helperMode, flag.Args()))
	}
	os.Exit(m.Run())
}

// runHelper is the child's whole program. args are the arguments after the
// first "--".
func runHelper(mode string, args []string) int {
	switch mode {
	case "argv":
		return printJSON(args)
	case "env":
		return printJSON(os.Environ())
	case "dir":
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprint(os.Stdout, wd)
		return 0
	case "stdin":
		n, err := io.Copy(io.Discard, os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprint(os.Stdout, n)
		return 0
	case "exit0":
		return 0
	case "exit3":
		fmt.Fprint(os.Stdout, "out")
		fmt.Fprint(os.Stderr, "err")
		return 3
	case "sigkill":
		p, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = p.Kill()
		}
		fmt.Fprintln(os.Stderr, "still alive after SIGKILL:", err)
		return 1
	case "block":
		time.Sleep(time.Hour)
		return 1
	case "ignore-interrupt":
		signal.Ignore(os.Interrupt)
		time.Sleep(time.Hour)
		return 1
	case "stdout-1024":
		_, err := os.Stdout.Write(bytes.Repeat([]byte("o"), 1024))
		return exitStatus(err)
	case "stdout-1mib":
		_, err := os.Stdout.Write(bytes.Repeat([]byte("o"), 1<<20))
		return exitStatus(err)
	case "stderr-1mib":
		_, err := os.Stderr.Write(bytes.Repeat([]byte("e"), 1<<20))
		return exitStatus(err)
	case "touch":
		return exitStatus(os.WriteFile(args[0], nil, 0o600))
	}
	fmt.Fprintln(os.Stderr, "unknown helper mode:", mode)
	return 2
}

func printJSON(v any) int {
	return exitStatus(json.NewEncoder(os.Stdout).Encode(v))
}

func exitStatus(err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// childEnv is the minimum every child gets: without GORACE's atexit_sleep_ms=0
// a race-enabled child sleeps for a second before it exits.
func childEnv() []string {
	return []string{"GORACE=atexit_sleep_ms=0"}
}

// helperCmd runs this test binary as a child in the given mode.
func helperCmd(t *testing.T, mode string, args ...string) atomiccli.Cmd {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return atomiccli.Cmd{
		Path: exe,
		Args: append([]string{"-atomiccli.helper=" + mode, "--"}, args...),
		Dir:  t.TempDir(),
		Env:  childEnv(),
	}
}

func testRunner() atomiccli.OSRunner {
	return atomiccli.OSRunner{WaitDelay: 10 * time.Second, MaxOutput: 1 << 20}
}

func TestOSRunner_Argv(t *testing.T) {
	t.Parallel()
	want := []string{"--", "--no-color", "-test.run=x", "-x", "a b", "", "é", "$HOME", "*", "two\nlines"}

	res, err := testRunner().Run(t.Context(), helperCmd(t, "argv", want...))
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)

	var got []string
	require.NoError(t, json.Unmarshal(res.Stdout, &got))
	require.Equal(t, want, got)
}

func TestOSRunner_Env(t *testing.T) {
	t.Parallel()
	env := []string{"GORACE=atexit_sleep_ms=0", "HOME=" + t.TempDir(), "DOCEDIT_PROBE=1"}
	c := helperCmd(t, "env")
	c.Env = env

	res, err := testRunner().Run(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)

	var got []string
	require.NoError(t, json.Unmarshal(res.Stdout, &got))
	require.Equal(t, env, got)
}

func TestOSRunner_Dir(t *testing.T) {
	t.Parallel()
	c := helperCmd(t, "dir")

	res, err := testRunner().Run(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)

	want, err := filepath.EvalSymlinks(c.Dir)
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(string(res.Stdout))
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestOSRunner_Stdin(t *testing.T) {
	t.Parallel()
	res, err := testRunner().Run(t.Context(), helperCmd(t, "stdin"))
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)
	require.Equal(t, "0", string(res.Stdout))
}

func TestOSRunner_Exit(t *testing.T) {
	t.Parallel()
	t.Run("non-zero exit is a Result", func(t *testing.T) {
		t.Parallel()
		res, err := testRunner().Run(t.Context(), helperCmd(t, "exit3"))
		require.NoError(t, err)
		require.Equal(t, atomiccli.Result{Stdout: []byte("out"), Stderr: []byte("err"), ExitCode: 3}, res)
	})
	t.Run("zero exit", func(t *testing.T) {
		t.Parallel()
		res, err := testRunner().Run(t.Context(), helperCmd(t, "exit0"))
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode)
	})
}

func TestOSRunner_Signal(t *testing.T) {
	t.Parallel()
	res, err := testRunner().Run(t.Context(), helperCmd(t, "sigkill"))
	require.NoError(t, err)
	require.Equal(t, 137, res.ExitCode, "stderr: %s", res.Stderr)
}

var errSentinelCause = errors.New("atomiccli test: sentinel cause")

func TestOSRunner_Cancellation(t *testing.T) {
	t.Parallel()
	t.Run("cancel cause ends a blocked child", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancelCause(t.Context())
		stop := context.AfterFunc(timeoutCtx(t, 500*time.Millisecond), func() { cancel(errSentinelCause) })
		defer stop()

		_, err := testRunner().Run(ctx, helperCmd(t, "block"))
		require.ErrorIs(t, err, errSentinelCause)
		require.ErrorIs(t, err, context.Cause(ctx))
	})
	t.Run("timeout cause ends a blocked child", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeoutCause(t.Context(), 500*time.Millisecond, errSentinelCause)
		defer cancel()

		_, err := testRunner().Run(ctx, helperCmd(t, "block"))
		require.ErrorIs(t, err, errSentinelCause)
		require.ErrorIs(t, err, context.Cause(ctx))
	})
	t.Run("a child ignoring the interrupt is killed after WaitDelay", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeoutCause(t.Context(), 500*time.Millisecond, errSentinelCause)
		defer cancel()
		r := testRunner()
		r.WaitDelay = 100 * time.Millisecond

		res, err := r.Run(ctx, helperCmd(t, "ignore-interrupt"))
		require.ErrorIs(t, err, errSentinelCause)
		require.ErrorIs(t, err, context.Cause(ctx))
		// 128 + SIGKILL: the kill after WaitDelay ended the child, not the
		// interrupt, which would have given 130.
		require.Equal(t, 137, res.ExitCode, "stderr: %s", res.Stderr)
	})
	t.Run("ctx cancelled before Run", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errSentinelCause)
		marker := filepath.Join(t.TempDir(), "started")

		_, err := testRunner().Run(ctx, helperCmd(t, "touch", marker))
		require.ErrorIs(t, err, errSentinelCause)
		require.ErrorIs(t, err, context.Cause(ctx))
		require.NoFileExists(t, marker)
	})
}

// timeoutCtx is a context that ends after d, for tests that cancel with a
// cause of their own rather than with a timeout.
func timeoutCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestOSRunner_OutputLimit(t *testing.T) {
	t.Parallel()
	r := atomiccli.OSRunner{WaitDelay: 10 * time.Second, MaxOutput: 1024}

	t.Run("exactly MaxOutput bytes is fine", func(t *testing.T) {
		t.Parallel()
		res, err := r.Run(t.Context(), helperCmd(t, "stdout-1024"))
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)
		require.Len(t, res.Stdout, 1024)
	})
	t.Run("1 MiB on stdout", func(t *testing.T) {
		t.Parallel()
		res, err := r.Run(t.Context(), helperCmd(t, "stdout-1mib"))
		require.ErrorIs(t, err, atomiccli.ErrOutputLimit)
		require.Equal(t, bytes.Repeat([]byte("o"), 1024), res.Stdout, "the first MaxOutput bytes are kept")
		require.LessOrEqual(t, len(res.Stderr), 1024)
	})
	t.Run("1 MiB on stderr", func(t *testing.T) {
		t.Parallel()
		res, err := r.Run(t.Context(), helperCmd(t, "stderr-1mib"))
		require.ErrorIs(t, err, atomiccli.ErrOutputLimit)
		require.LessOrEqual(t, len(res.Stdout), 1024)
		require.Equal(t, bytes.Repeat([]byte("e"), 1024), res.Stderr, "the first MaxOutput bytes are kept")
	})
}

func TestOSRunner_Invalid(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		runner atomiccli.OSRunner
		modify func(c *atomiccli.Cmd)
	}{
		{name: "empty Path", runner: testRunner(), modify: func(c *atomiccli.Cmd) { c.Path = "" }},
		{name: "relative Path", runner: testRunner(), modify: func(c *atomiccli.Cmd) { c.Path = "atomic" }},
		{name: "empty Dir", runner: testRunner(), modify: func(c *atomiccli.Cmd) { c.Dir = "" }},
		{name: "relative Dir", runner: testRunner(), modify: func(c *atomiccli.Cmd) { c.Dir = "." }},
		{name: "nil Env", runner: testRunner(), modify: func(c *atomiccli.Cmd) { c.Env = nil }},
		{name: "zero WaitDelay", runner: atomiccli.OSRunner{MaxOutput: 1024}},
		{name: "negative WaitDelay", runner: atomiccli.OSRunner{WaitDelay: -time.Second, MaxOutput: 1024}},
		{name: "zero MaxOutput", runner: atomiccli.OSRunner{WaitDelay: time.Second}},
		{name: "negative MaxOutput", runner: atomiccli.OSRunner{WaitDelay: time.Second, MaxOutput: -1}},
		{name: "zero OSRunner", runner: atomiccli.OSRunner{}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			marker := filepath.Join(t.TempDir(), "started")
			c := helperCmd(t, "touch", marker)
			if tc.modify != nil {
				tc.modify(&c)
			}

			_, err := tc.runner.Run(t.Context(), c)
			require.ErrorIs(t, err, atomiccli.ErrInvalidCmd)
			require.NoFileExists(t, marker)
		})
	}
}

func TestOSRunner_EmptyEnvIsValid(t *testing.T) {
	t.Parallel()
	c := helperCmd(t, "env")
	c.Env = []string{}

	res, err := testRunner().Run(t.Context(), c)
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode, "stderr: %s", res.Stderr)

	var got []string
	require.NoError(t, json.Unmarshal(res.Stdout, &got))
	require.Empty(t, got)
}

func TestOSRunner_MissingBinary(t *testing.T) {
	t.Parallel()
	c := atomiccli.Cmd{
		Path: filepath.Join(t.TempDir(), "missing"),
		Dir:  t.TempDir(),
		Env:  childEnv(),
	}

	_, err := testRunner().Run(t.Context(), c)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotErrorIs(t, err, atomiccli.ErrInvalidCmd)
}

func TestOSRunner_MissingDir(t *testing.T) {
	t.Parallel()
	c := helperCmd(t, "exit0")
	c.Dir = filepath.Join(t.TempDir(), "missing")

	_, err := testRunner().Run(t.Context(), c)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotErrorIs(t, err, atomiccli.ErrInvalidCmd)
}
