package atomicclitest_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
)

var _ atomiccli.Runner = (*atomicclitest.Script)(nil)

func cmd(args ...string) atomiccli.Cmd {
	return atomiccli.Cmd{Path: "/bin/atomic", Args: args, Dir: "/work", Env: []string{"HOME=/h"}}
}

func TestScriptUsesStepsInOrder(t *testing.T) {
	t.Parallel()
	errSecond := errors.New("second")
	s := atomicclitest.New(
		atomicclitest.Step{Args: []string{"--no-color", "status"}, Result: atomiccli.Result{Stdout: []byte("one")}},
		atomicclitest.Step{Args: []string{"--no-color", "log"}, Result: atomiccli.Result{ExitCode: 2}, Err: errSecond},
	)

	res, err := s.Run(t.Context(), cmd("--no-color", "status"))
	require.NoError(t, err)
	require.Equal(t, atomiccli.Result{Stdout: []byte("one")}, res)

	res, err = s.Run(t.Context(), cmd("--no-color", "log"))
	require.Same(t, errSecond, err)
	require.Equal(t, atomiccli.Result{ExitCode: 2}, res)

	require.NoError(t, s.Done())
	require.Equal(t, []atomiccli.Cmd{cmd("--no-color", "status"), cmd("--no-color", "log")}, s.Calls())
}

func TestScriptDo(t *testing.T) {
	t.Parallel()
	errDo := errors.New("from do")
	var got []atomiccli.Cmd
	s := atomicclitest.New(
		atomicclitest.Step{
			Args:   []string{"--no-color", "record"},
			Result: atomiccli.Result{Stdout: []byte("r")},
			Err:    errors.New("replaced"),
			Do: func(c atomiccli.Cmd) error {
				got = append(got, c)
				return errDo
			},
		},
		atomicclitest.Step{
			Args: []string{"--no-color", "status"},
			Err:  errors.New("kept"),
			Do: func(c atomiccli.Cmd) error {
				got = append(got, c)
				return nil
			},
		},
	)

	res, err := s.Run(t.Context(), cmd("--no-color", "record"))
	require.Same(t, errDo, err)
	require.Equal(t, atomiccli.Result{Stdout: []byte("r")}, res)

	_, err = s.Run(t.Context(), cmd("--no-color", "status"))
	require.EqualError(t, err, "kept")

	require.Equal(t, []atomiccli.Cmd{cmd("--no-color", "record"), cmd("--no-color", "status")}, got)
	require.NoError(t, s.Done())
}

func TestScriptUnexpectedArgv(t *testing.T) {
	t.Parallel()
	s := atomicclitest.New(atomicclitest.Step{Args: []string{"--no-color", "status"}})

	_, err := s.Run(t.Context(), cmd("--no-color", "log"))
	require.ErrorIs(t, err, atomicclitest.ErrUnexpectedCall)
	require.ErrorContains(t, err, "call 0")
	require.ErrorContains(t, err, `"log"`)
	require.ErrorContains(t, err, `"status"`)

	// The mismatch consumed nothing: the step still matches.
	_, err = s.Run(t.Context(), cmd("--no-color", "status"))
	require.NoError(t, err)

	err = s.Done()
	require.ErrorIs(t, err, atomicclitest.ErrUnexpectedCall)
	require.ErrorContains(t, err, "call 0")
	require.Len(t, s.Calls(), 2)
}

func TestScriptExtraCall(t *testing.T) {
	t.Parallel()
	s := atomicclitest.New(atomicclitest.Step{Args: []string{"--no-color", "status"}})

	_, err := s.Run(t.Context(), cmd("--no-color", "status"))
	require.NoError(t, err)
	_, err = s.Run(t.Context(), cmd("--no-color", "status"))
	require.ErrorIs(t, err, atomicclitest.ErrUnexpectedCall)
	require.ErrorContains(t, err, "call 1")

	err = s.Done()
	require.ErrorIs(t, err, atomicclitest.ErrUnexpectedCall)
	require.ErrorContains(t, err, "call 1")
}

func TestScriptUnusedStep(t *testing.T) {
	t.Parallel()
	s := atomicclitest.New(
		atomicclitest.Step{Args: []string{"--no-color", "status"}},
		atomicclitest.Step{Args: []string{"--no-color", "log"}},
	)
	_, err := s.Run(t.Context(), cmd("--no-color", "status"))
	require.NoError(t, err)

	err = s.Done()
	require.Error(t, err)
	require.NotErrorIs(t, err, atomicclitest.ErrUnexpectedCall)
	require.ErrorContains(t, err, "step 1 unused")
	require.ErrorContains(t, err, `"log"`)
}

func TestScriptRecordsCopies(t *testing.T) {
	t.Parallel()
	args := []string{"--no-color", "status"}
	s := atomicclitest.New(atomicclitest.Step{Args: args})

	// Changing the step's slice after New leaves the step alone.
	stepArgs := []string{"--no-color", "status"}
	s2 := atomicclitest.New(atomicclitest.Step{Args: stepArgs})
	stepArgs[1] = "log"
	_, err := s2.Run(t.Context(), cmd("--no-color", "status"))
	require.NoError(t, err)

	c := cmd(args...)
	_, err = s.Run(t.Context(), c)
	require.NoError(t, err)

	// Changing the caller's Cmd, or what Calls returned, leaves the record alone.
	c.Args[1] = "mutated"
	c.Env[0] = "HOME=/mutated"
	calls := s.Calls()
	calls[0].Args[0] = "mutated"
	require.Equal(t, []atomiccli.Cmd{cmd("--no-color", "status")}, s.Calls())
}

func TestScriptUnderClientConcurrently(t *testing.T) {
	t.Parallel()
	const n = 8
	steps := make([]atomicclitest.Step, n)
	for i := range steps {
		steps[i] = atomicclitest.Step{
			Args:   []string{"--no-color", "status", "--json"},
			Result: atomiccli.Result{Stdout: []byte("{}")},
		}
	}
	s := atomicclitest.New(steps...)
	c, err := atomiccli.NewClient(s, "/bin/atomic", []string{"HOME=/h"})
	require.NoError(t, err)

	type outcome struct {
		res atomiccli.Result
		err error
	}
	results := make(chan outcome, n)
	for range n {
		go func() {
			res, err := c.Run(t.Context(), "/work", atomiccli.Command{Sub: []string{"status"}, Flags: []string{"--json"}})
			results <- outcome{res: res, err: err}
		}()
	}
	for range n {
		o := <-results
		require.NoError(t, o.err)
		require.Equal(t, atomiccli.Result{Stdout: []byte("{}")}, o.res)
	}

	require.NoError(t, s.Done())
	calls := s.Calls()
	require.Len(t, calls, n)
	for _, call := range calls {
		require.Equal(t, atomiccli.Cmd{
			Path: "/bin/atomic",
			Args: []string{"--no-color", "status", "--json"},
			Dir:  "/work",
			Env:  []string{"HOME=/h"},
		}, call)
	}
}
