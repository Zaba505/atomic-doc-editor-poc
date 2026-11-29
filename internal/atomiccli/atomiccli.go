// Package atomiccli is the module's process boundary. It runs one program with
// an explicit argv, working directory and environment, and nothing about the
// run is inherited from the server's own process.
//
// [OSRunner] is the only implementation that starts a real process. Every other
// package takes a [Runner], so its tests can pass in a fake.
package atomiccli

import (
	"context"
	"errors"
)

// Cmd is one run of a program. Nothing is inherited from the server's process.
type Cmd struct {
	Path string   // absolute program path; never resolved against the real PATH
	Args []string // argv after the program name
	Dir  string   // absolute working directory
	Env  []string // the child's whole environment; nil is invalid (never "inherit")
}

// Result is what a program left behind when it ended.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs a program to completion. A non-zero exit is a Result, not an error.
//
// Errors: [ErrInvalidCmd]; start failures (wrapping [io/fs.ErrNotExist] for a
// missing binary, and also for a Dir that does not exist, since the child's
// chdir fails the same way); [context.Cause] of ctx when ctx ends first;
// [ErrOutputLimit].
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

// RunnerFunc adapts a function to a [Runner].
type RunnerFunc func(ctx context.Context, c Cmd) (Result, error)

// Run calls f(ctx, c).
func (f RunnerFunc) Run(ctx context.Context, c Cmd) (Result, error) {
	return f(ctx, c)
}

var (
	// ErrInvalidCmd is returned, before anything is started, for a Cmd or a
	// Runner configuration that breaks the contract.
	ErrInvalidCmd = errors.New("atomiccli: invalid command")

	// ErrOutputLimit is returned when a program wrote more than the runner
	// keeps on stdout or stderr.
	ErrOutputLimit = errors.New("atomiccli: output limit exceeded")

	// ErrNotFound is returned by [LookPath] when no directory on the PATH it
	// was given holds an executable of that name.
	ErrNotFound = errors.New("atomiccli: atomic not found on PATH")
)
