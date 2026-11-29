package atomiccli_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

const (
	testBin = "/opt/atomic/bin/atomic"
	testDir = "/work/project"
)

// testEnv returns a fresh environment, so parallel tests never share one slice.
func testEnv() []string { return []string{"HOME=/home/u", "NO_COLOR=1"} }

// recorder is a recording RunnerFunc that answers every call with res and err.
type recorder struct {
	calls []atomiccli.Cmd
	ctxs  []context.Context
	res   atomiccli.Result
	err   error
}

func (r *recorder) runner() atomiccli.RunnerFunc {
	return func(ctx context.Context, c atomiccli.Cmd) (atomiccli.Result, error) {
		r.calls = append(r.calls, c)
		r.ctxs = append(r.ctxs, ctx)
		return r.res, r.err
	}
}

func newClient(t *testing.T, r atomiccli.Runner) *atomiccli.Client {
	t.Helper()
	c, err := atomiccli.NewClient(r, testBin, testEnv())
	require.NoError(t, err)
	return c
}

func TestNewClientRequiresEveryArgument(t *testing.T) {
	t.Parallel()
	called := false
	r := atomiccli.RunnerFunc(func(context.Context, atomiccli.Cmd) (atomiccli.Result, error) {
		called = true
		return atomiccli.Result{}, nil
	})

	cases := map[string]struct {
		r   atomiccli.Runner
		bin string
		env []string
	}{
		"nil runner":   {r: nil, bin: testBin, env: testEnv()},
		"empty bin":    {r: r, bin: "", env: testEnv()},
		"relative bin": {r: r, bin: "bin/atomic", env: testEnv()},
		"bare bin":     {r: r, bin: "atomic", env: testEnv()},
		"nil env":      {r: r, bin: testBin, env: nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := atomiccli.NewClient(tc.r, tc.bin, tc.env)
			require.ErrorIs(t, err, atomiccli.ErrInvalidCmd)
			require.Nil(t, c)
		})
	}
	require.False(t, called)

	c, err := atomiccli.NewClient(r, testBin, []string{})
	require.NoError(t, err)
	require.NotNil(t, c)
}

func TestClientRunBuildsArgv(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		cmd  atomiccli.Command
		want []string
	}{
		"version": {
			cmd:  atomiccli.Command{Flags: []string{"--version"}},
			want: []string{"--no-color", "--version"},
		},
		"status": {
			cmd:  atomiccli.Command{Sub: []string{"status"}, Flags: []string{"--json"}},
			want: []string{"--no-color", "status", "--json"},
		},
		"remote verbose": {
			cmd:  atomiccli.Command{Sub: []string{"remote"}, Flags: []string{"--verbose"}},
			want: []string{"--no-color", "remote", "--verbose"},
		},
		"view create": {
			cmd: atomiccli.Command{
				Sub:      []string{"view", "create"},
				Flags:    []string{"--from=dev"},
				Operands: []string{"feature"},
			},
			want: []string{"--no-color", "view", "create", "--from=dev", "--", "feature"},
		},
		"record with hostile values": {
			cmd: atomiccli.Command{
				Sub:      []string{"record"},
				Flags:    []string{"--identity=alice", "--message=-rf a=b\nsecond line"},
				Operands: []string{"a b.md", "--no-color", "-x.md", "--"},
			},
			want: []string{
				"--no-color", "record", "--identity=alice", "--message=-rf a=b\nsecond line",
				"--", "a b.md", "--no-color", "-x.md", "--",
			},
		},
		"flag values allow anything after the first equals": {
			cmd: atomiccli.Command{
				Sub:   []string{"log"},
				Flags: []string{"--format=", "--path= spaced = more ==", "--x-y=--z"},
			},
			want: []string{"--no-color", "log", "--format=", "--path= spaced = more ==", "--x-y=--z"},
		},
		"sub only": {
			cmd:  atomiccli.Command{Sub: []string{"view", "list"}},
			want: []string{"--no-color", "view", "list"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			c := newClient(t, rec.runner())
			ctx := context.WithValue(t.Context(), ctxKey{}, name)

			res, err := c.Run(ctx, testDir, tc.cmd)
			require.NoError(t, err)
			require.Equal(t, atomiccli.Result{}, res)

			require.Len(t, rec.calls, 1)
			require.Equal(t, atomiccli.Cmd{Path: testBin, Args: tc.want, Dir: testDir, Env: testEnv()}, rec.calls[0])
			require.Same(t, ctx, rec.ctxs[0])
		})
	}
}

func TestClientRunPutsEveryOperandAfterOneSeparator(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	c := newClient(t, rec.runner())

	_, err := c.Run(t.Context(), testDir, atomiccli.Command{
		Sub:      []string{"record"},
		Flags:    []string{"--identity=alice", "--message=-m=x\ny"},
		Operands: []string{"a b.md", "--no-color", "-x.md", "--"},
	})
	require.NoError(t, err)
	require.Len(t, rec.calls, 1)

	args := rec.calls[0].Args
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	require.Equal(t, 4, sep)
	require.Equal(t, []string{"a b.md", "--no-color", "-x.md", "--"}, args[sep+1:])
}

func TestClientRunRefusesInvalidCommands(t *testing.T) {
	t.Parallel()
	type tc struct {
		dir string
		cmd atomiccli.Command
	}
	cases := map[string]tc{}
	for _, s := range []string{"", "View", "view create", "-v", "1x", "view_create", "vi\x00ew"} {
		cases[fmt.Sprintf("sub %q", s)] = tc{dir: testDir, cmd: atomiccli.Command{Sub: []string{"view", s}}}
	}
	for _, f := range []string{"--", "-v", "json", "--=x", "--Json", "---x", "--no-color", "--no-color=", "--no-color=always", "--js\x00on", "--message=a\x00b"} {
		cases[fmt.Sprintf("flag %q", f)] = tc{dir: testDir, cmd: atomiccli.Command{Sub: []string{"status"}, Flags: []string{f}}}
	}
	cases["NUL in operand"] = tc{dir: testDir, cmd: atomiccli.Command{Sub: []string{"record"}, Operands: []string{"a\x00.md"}}}
	cases["empty command"] = tc{dir: testDir, cmd: atomiccli.Command{}}
	cases["operands only"] = tc{dir: testDir, cmd: atomiccli.Command{Operands: []string{"x"}}}
	cases["relative dir"] = tc{dir: "work/project", cmd: atomiccli.Command{Sub: []string{"status"}}}
	cases["empty dir"] = tc{dir: "", cmd: atomiccli.Command{Sub: []string{"status"}}}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			c := newClient(t, rec.runner())

			_, err := c.Run(t.Context(), tc.dir, tc.cmd)
			require.ErrorIs(t, err, atomiccli.ErrInvalidCmd)
			require.Empty(t, rec.calls)
		})
	}
}

func TestClientRunReturnsRunnerErrorUnchanged(t *testing.T) {
	t.Parallel()
	ctxErr := errors.New("shutting down")
	cases := map[string]error{
		"not exist":    fmt.Errorf("start atomic: %w", fs.ErrNotExist),
		"output limit": fmt.Errorf("stdout: %w", atomiccli.ErrOutputLimit),
		"ctx cause":    ctxErr,
	}
	for name, runErr := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := atomiccli.Result{Stdout: []byte("partial"), ExitCode: -1}
			rec := &recorder{res: want, err: runErr}
			c := newClient(t, rec.runner())

			res, err := c.Run(t.Context(), testDir, atomiccli.Command{Sub: []string{"status"}})
			require.Same(t, runErr, err)
			require.Equal(t, want, res)

			var exitErr *atomiccli.ExitError
			require.False(t, errors.As(err, &exitErr))
		})
	}

	rec := &recorder{err: fmt.Errorf("start atomic: %w", fs.ErrNotExist)}
	_, err := newClient(t, rec.runner()).Run(t.Context(), testDir, atomiccli.Command{Flags: []string{"--version"}})
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestClientRunExitCodes(t *testing.T) {
	t.Parallel()

	t.Run("zero", func(t *testing.T) {
		t.Parallel()
		want := atomiccli.Result{Stdout: []byte("ok\n")}
		rec := &recorder{res: want}
		res, err := newClient(t, rec.runner()).Run(t.Context(), testDir, atomiccli.Command{Sub: []string{"status"}})
		require.NoError(t, err)
		require.Equal(t, want, res)
	})

	t.Run("non-zero", func(t *testing.T) {
		t.Parallel()
		want := atomiccli.Result{Stdout: []byte("stdout-secret"), Stderr: []byte("✗ stderr-secret"), ExitCode: 1}
		rec := &recorder{res: want}
		cmd := atomiccli.Command{
			Sub:      []string{"record"},
			Flags:    []string{"--identity=alice", "--message=secret-msg"},
			Operands: []string{"secret/path.md"},
		}

		res, err := newClient(t, rec.runner()).Run(t.Context(), testDir, cmd)
		require.Equal(t, want, res)

		var exitErr *atomiccli.ExitError
		require.ErrorAs(t, err, &exitErr)
		require.Equal(t, 1, exitErr.Code)
		require.Equal(t, "✗ stderr-secret", exitErr.Stderr)
		require.Equal(t, "stdout-secret", exitErr.Stdout)
		require.Equal(t, []string{"record"}, exitErr.Sub)

		msg := err.Error()
		require.Equal(t, "atomic record: exit status 1", msg)
		for _, secret := range []string{"alice", "secret-msg", "secret/path.md", "stdout-secret", "stderr-secret"} {
			require.NotContains(t, msg, secret)
		}

		// ExitError.Sub is a copy: changing the Command afterwards leaves it alone.
		cmd.Sub[0] = "changed"
		require.Equal(t, []string{"record"}, exitErr.Sub)
	})
}

func TestExitErrorError(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err  atomiccli.ExitError
		want string
	}{
		"two words": {err: atomiccli.ExitError{Sub: []string{"view", "create"}, Code: 1}, want: "atomic view create: exit status 1"},
		"no sub":    {err: atomiccli.ExitError{Code: 2}, want: "atomic: exit status 2"},
		"output": {
			err:  atomiccli.ExitError{Sub: []string{"push"}, Code: 3, Stdout: "out", Stderr: "err"},
			want: "atomic push: exit status 3",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, tc.err.Error())
		})
	}
}

func TestClientRunPassesEnvCopy(t *testing.T) {
	t.Parallel()
	env := []string{"HOME=/home/u"}
	rec := &recorder{}
	c, err := atomiccli.NewClient(rec.runner(), testBin, env)
	require.NoError(t, err)

	// Changing the caller's slice after NewClient does not change the Client.
	env[0] = "HOME=/elsewhere"
	_, err = c.Run(t.Context(), testDir, atomiccli.Command{Sub: []string{"status"}})
	require.NoError(t, err)

	// Nor does a Runner that changes the Cmd it was given.
	rec.calls[0].Env[0] = "HOME=/mutated"
	_, err = c.Run(t.Context(), testDir, atomiccli.Command{Sub: []string{"status"}})
	require.NoError(t, err)

	require.Len(t, rec.calls, 2)
	require.Equal(t, []string{"HOME=/home/u"}, rec.calls[1].Env)
}
