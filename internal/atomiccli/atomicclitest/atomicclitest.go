// Package atomicclitest provides a scripted fake [atomiccli.Runner], so tests
// of the packages above atomiccli run without the real atomic binary.
//
// Nothing here imports testing or calls t.Fatal: a [Script] runs on whatever
// goroutine calls it, including a server's. Tests assert on [Script.Calls] and
// [Script.Done] from the test's own goroutine.
package atomicclitest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// ErrUnexpectedCall is wrapped by the error a [Script] returns for a call that
// matches no step, and by [Script.Done] when there was one.
var ErrUnexpectedCall = errors.New("atomicclitest: unexpected call")

// Step is one expected call and what it answers.
type Step struct {
	// Args is the whole argv as atomiccli.Client builds it, "--no-color"
	// included.
	Args []string

	// Result is returned to the matching call.
	Result atomiccli.Result

	// Err is returned beside Result, unless Do returns an error.
	Err error

	// Do, if set, runs with the matching call's Cmd, outside the Script's
	// lock. A non-nil error from it replaces Err.
	Do func(atomiccli.Cmd) error
}

// Script is a fake [atomiccli.Runner] that answers calls from an ordered list
// of steps. It is safe for concurrent use.
type Script struct {
	mu         sync.Mutex
	steps      []Step
	next       int
	calls      []atomiccli.Cmd
	unexpected []error
}

// New returns a Script that expects exactly steps, in order.
func New(steps ...Step) *Script {
	s := &Script{steps: make([]Step, len(steps))}
	for i, st := range steps {
		st.Args = slices.Clone(st.Args)
		s.steps[i] = st
	}
	return s
}

// Run records c and compares its Args with the next unused step. A match
// consumes the step and returns its Result, with Do's error if Do returns
// one and otherwise with Err. A mismatch, or a call after the last step,
// consumes nothing and returns an error wrapping [ErrUnexpectedCall].
func (s *Script) Run(ctx context.Context, c atomiccli.Cmd) (atomiccli.Result, error) {
	s.mu.Lock()
	index := len(s.calls)
	s.calls = append(s.calls, copyCmd(c))

	if s.next >= len(s.steps) {
		err := fmt.Errorf("%w: call %d: argv %q, but every step is used", ErrUnexpectedCall, index, c.Args)
		s.unexpected = append(s.unexpected, err)
		s.mu.Unlock()
		return atomiccli.Result{}, err
	}
	step := s.steps[s.next]
	if !slices.Equal(step.Args, c.Args) {
		err := fmt.Errorf("%w: call %d: argv %q, want step %d's argv %q", ErrUnexpectedCall, index, c.Args, s.next, step.Args)
		s.unexpected = append(s.unexpected, err)
		s.mu.Unlock()
		return atomiccli.Result{}, err
	}
	s.next++
	s.mu.Unlock()

	res := copyResult(step.Result)
	if step.Do != nil {
		if err := step.Do(copyCmd(c)); err != nil {
			return res, err
		}
	}
	return res, step.Err
}

// Calls returns a copy of every Cmd the Script was called with, in call
// order, the unexpected ones included.
func (s *Script) Calls() []atomiccli.Cmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := make([]atomiccli.Cmd, len(s.calls))
	for i, c := range s.calls {
		calls[i] = copyCmd(c)
	}
	return calls
}

// Done returns nil when every step was used and no call was unexpected.
// Otherwise it returns an error listing each unused step and each unexpected
// call; when there was an unexpected call, it wraps [ErrUnexpectedCall].
func (s *Script) Done() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for i := s.next; i < len(s.steps); i++ {
		errs = append(errs, fmt.Errorf("atomicclitest: step %d unused: argv %q", i, s.steps[i].Args))
	}
	errs = append(errs, s.unexpected...)
	return errors.Join(errs...)
}

func copyCmd(c atomiccli.Cmd) atomiccli.Cmd {
	c.Args = slices.Clone(c.Args)
	c.Env = slices.Clone(c.Env)
	return c
}

func copyResult(r atomiccli.Result) atomiccli.Result {
	r.Stdout = slices.Clone(r.Stdout)
	r.Stderr = slices.Clone(r.Stderr)
	return r
}
