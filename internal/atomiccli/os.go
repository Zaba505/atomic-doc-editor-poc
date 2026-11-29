package atomiccli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// OSRunner is the OS edge: it runs a [Cmd] as a real child process. It is the
// only code in the module that imports os/exec.
//
// Both fields are required (> 0), so the zero OSRunner refuses every Cmd.
//
// WaitDelay bounds more than cancellation. Once the child has exited, Run also
// waits at most WaitDelay for its stdout and stderr to close, which a
// grandchild still holding them open would otherwise delay forever. When that
// bound is hit after an exit 0, Run returns an error wrapping
// [exec.ErrWaitDelay].
type OSRunner struct {
	WaitDelay time.Duration // after the interrupt sent on cancel, before kill
	MaxOutput int           // bytes kept per stream
}

// Run starts c and waits for it to end.
//
// The child gets exactly c.Path, c.Args, c.Dir and c.Env, and /dev/null as
// stdin, so it can never wait for input. When ctx is done, the child is sent
// [os.Interrupt], and it is killed if it is still running WaitDelay later.
//
// Once the child has ended, Run reports, in this order: [context.Cause] of ctx
// when ctx is done, whatever the exit status; [ErrOutputLimit] when either
// stream was longer than MaxOutput bytes; and otherwise the exit status, as a
// Result with a nil error. A child killed by a signal reports ExitCode as 128
// plus the signal number. The returned Result never holds more than MaxOutput
// bytes per stream.
func (r OSRunner) Run(ctx context.Context, c Cmd) (Result, error) {
	if err := r.check(c); err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		return Result{}, cancelled(ctx, c)
	}

	stdout := &boundedBuffer{max: r.MaxOutput}
	stderr := &boundedBuffer{max: r.MaxOutput}

	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Dir = c.Dir
	// A non-nil Env is the child's whole environment: exec adds neither
	// os.Environ() nor PWD to it.
	cmd.Env = c.Env
	cmd.Stdin = nil
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = r.WaitDelay

	runErr := cmd.Run()

	res := Result{Stdout: stdout.buf, Stderr: stderr.buf}
	if cmd.ProcessState != nil {
		res.ExitCode = exitCode(cmd.ProcessState)
	}

	if ctx.Err() != nil {
		return res, cancelled(ctx, c)
	}
	if stdout.overflow {
		return res, fmt.Errorf("%w: %s: stdout is longer than %d bytes", ErrOutputLimit, c.Path, r.MaxOutput)
	}
	if stderr.overflow {
		return res, fmt.Errorf("%w: %s: stderr is longer than %d bytes", ErrOutputLimit, c.Path, r.MaxOutput)
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return res, nil
		}
		return res, fmt.Errorf("atomiccli: run %s: %w", c.Path, runErr)
	}
	return res, nil
}

func (r OSRunner) check(c Cmd) error {
	switch {
	case r.WaitDelay <= 0:
		return fmt.Errorf("%w: WaitDelay must be positive, got %s", ErrInvalidCmd, r.WaitDelay)
	case r.MaxOutput <= 0:
		return fmt.Errorf("%w: MaxOutput must be positive, got %d", ErrInvalidCmd, r.MaxOutput)
	case !filepath.IsAbs(c.Path):
		return fmt.Errorf("%w: Path must be absolute, got %q", ErrInvalidCmd, c.Path)
	case !filepath.IsAbs(c.Dir):
		return fmt.Errorf("%w: Dir must be absolute, got %q", ErrInvalidCmd, c.Dir)
	case c.Env == nil:
		return fmt.Errorf("%w: Env must not be nil", ErrInvalidCmd)
	}
	return nil
}

func cancelled(ctx context.Context, c Cmd) error {
	return fmt.Errorf("atomiccli: run %s: %w", c.Path, context.Cause(ctx))
}

// exitCode reports a signal death as 128 plus the signal number, the shell's
// convention, where os.ProcessState.ExitCode reports -1.
func exitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// boundedBuffer keeps the first max bytes written to it and discards the
// rest. It never returns an error, so the child is never left blocked on a
// full pipe; overflow records that something was discarded.
type boundedBuffer struct {
	buf      []byte
	max      int
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := min(len(p), b.max-len(b.buf))
	b.buf = append(b.buf, p[:n]...)
	if n < len(p) {
		b.overflow = true
	}
	return len(p), nil
}
