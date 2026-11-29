package atomiccli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// noColor is the global flag that leads every argv. atomic reads it only
// before "--": after the separator it is a positional (D18).
const noColor = "--no-color"

// word is the shape of a subcommand word and of a flag's name.
var word = regexp.MustCompile(`^[a-z][a-z-]*$`)

// Command is one atomic invocation, in the only shape [Client] accepts (D18).
type Command struct {
	Sub      []string // subcommand words, e.g. {"view", "create"}; each matches ^[a-z][a-z-]*$
	Flags    []string // each "--name" or "--name=value"; never "--" and never a bare value
	Operands []string // positionals; always placed after "--"
}

// Client runs atomic. The argv is always
//
//	--no-color <Sub...> <Flags...> [-- <Operands...>]
//
// so a file name, view name or message can never be read as an option.
//
// A Client never changes after [NewClient], so Run is safe for concurrent use
// when its [Runner] is.
type Client struct {
	runner Runner
	bin    string
	env    []string
}

// NewClient returns a Client that runs the program at bin through r, giving
// it exactly env as its environment. All three are required: a nil r, an
// empty or relative bin, or a nil env is an error wrapping [ErrInvalidCmd].
// NewClient does no I/O.
func NewClient(r Runner, bin string, env []string) (*Client, error) {
	switch {
	case r == nil:
		return nil, fmt.Errorf("%w: client: runner is nil", ErrInvalidCmd)
	case bin == "":
		return nil, fmt.Errorf("%w: client: binary path is empty", ErrInvalidCmd)
	case !filepath.IsAbs(bin):
		return nil, fmt.Errorf("%w: client: binary path must be absolute", ErrInvalidCmd)
	case env == nil:
		return nil, fmt.Errorf("%w: client: environment is nil", ErrInvalidCmd)
	}
	return &Client{runner: r, bin: bin, env: slices.Clone(env)}, nil
}

// Run builds cmd's argv, runs it once in dir, which must be absolute, and
// returns what the program left behind.
//
// A cmd that breaks the shape, or a relative dir, is an error wrapping
// [ErrInvalidCmd], and nothing is run. A [Runner] error is returned unchanged
// beside the Runner's Result. A non-zero exit returns the Result and an
// [*ExitError].
func (c *Client) Run(ctx context.Context, dir string, cmd Command) (Result, error) {
	argv, err := buildArgv(cmd)
	if err != nil {
		return Result{}, err
	}
	if !filepath.IsAbs(dir) {
		return Result{}, fmt.Errorf("%w: dir must be an absolute path", ErrInvalidCmd)
	}

	res, err := c.runner.Run(ctx, Cmd{
		Path: c.bin,
		Args: argv,
		Dir:  dir,
		Env:  slices.Clone(c.env),
	})
	if err != nil {
		return res, err
	}
	if res.ExitCode != 0 {
		return res, &ExitError{
			Sub:    slices.Clone(cmd.Sub),
			Code:   res.ExitCode,
			Stdout: string(res.Stdout),
			Stderr: string(res.Stderr),
		}
	}
	return res, nil
}

// buildArgv checks cmd against D18's shape and builds its argv. Its errors
// name the part of cmd at fault by position, never by value, since a flag's
// value or an operand can be a message or a path.
func buildArgv(cmd Command) ([]string, error) {
	if len(cmd.Sub) == 0 && len(cmd.Flags) == 0 {
		return nil, fmt.Errorf("%w: command has neither subcommand words nor flags", ErrInvalidCmd)
	}
	for i, s := range cmd.Sub {
		if !word.MatchString(s) {
			return nil, fmt.Errorf("%w: subcommand word %d does not match %s", ErrInvalidCmd, i, word)
		}
	}
	for i, f := range cmd.Flags {
		if err := checkFlag(f); err != nil {
			return nil, fmt.Errorf("%w: flag %d: %w", ErrInvalidCmd, i, err)
		}
	}
	for i, o := range cmd.Operands {
		if strings.IndexByte(o, 0) >= 0 {
			return nil, fmt.Errorf("%w: operand %d contains a NUL byte", ErrInvalidCmd, i)
		}
	}

	argv := make([]string, 0, 2+len(cmd.Sub)+len(cmd.Flags)+len(cmd.Operands))
	argv = append(argv, noColor)
	argv = append(argv, cmd.Sub...)
	argv = append(argv, cmd.Flags...)
	if len(cmd.Operands) > 0 {
		argv = append(argv, "--")
		argv = append(argv, cmd.Operands...)
	}
	return argv, nil
}

// checkFlag reports whether f is "--name" or "--name=value". Anything may
// follow the first "=" except a NUL byte.
func checkFlag(f string) error {
	rest, ok := strings.CutPrefix(f, "--")
	if !ok {
		return errors.New("does not start with --")
	}
	name, value, _ := strings.Cut(rest, "=")
	switch {
	case !word.MatchString(name):
		return fmt.Errorf("name does not match %s", word)
	case name == noColor[2:]:
		return errors.New("--no-color is added by Client")
	case strings.IndexByte(value, 0) >= 0:
		return errors.New("value contains a NUL byte")
	}
	return nil
}

// ExitError is a run of atomic that exited non-zero. Stdout and Stderr hold
// what it wrote, for whoever classifies the failure; Error never shows them.
type ExitError struct {
	Sub            []string
	Code           int
	Stdout, Stderr string
}

// Error returns only "atomic <sub>: exit status <code>", or "atomic: exit
// status <code>" when Sub is empty. It never contains a flag, an operand or
// the program's output (section 8.2).
func (e *ExitError) Error() string {
	var b strings.Builder
	b.WriteString("atomic")
	if len(e.Sub) > 0 {
		b.WriteByte(' ')
		b.WriteString(strings.Join(e.Sub, " "))
	}
	b.WriteString(": exit status ")
	b.WriteString(strconv.Itoa(e.Code))
	return b.String()
}
