package setup_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
)

func TestPhase_String(t *testing.T) {
	t.Parallel()
	for p, want := range map[setup.Phase]string{
		setup.Unconfigured: "Unconfigured",
		setup.Cloning:      "Cloning",
		setup.Ready:        "Ready",
		setup.Phase(0):     "Phase(0)",
		setup.Phase(99):    "Phase(99)",
	} {
		require.Equal(t, want, p.String())
	}
}

func TestReason_String(t *testing.T) {
	t.Parallel()
	want := []string{
		"NotConfigured", "SetupInProgress", "AlreadyConfigured", "InvalidArgument",
		"Config", "Auth", "Offline", "NotFound", "Remote", "Timeout", "Clone",
		"Interrupted", "Unavailable", "Internal",
	}
	reasons := []setup.Reason{
		setup.NotConfigured, setup.SetupInProgress, setup.AlreadyConfigured, setup.InvalidArgument,
		setup.Config, setup.Auth, setup.Offline, setup.NotFound, setup.Remote, setup.Timeout, setup.Clone,
		setup.Interrupted, setup.Unavailable, setup.Internal,
	}
	require.Len(t, reasons, len(want))
	seen := map[setup.Reason]bool{}
	for i, r := range reasons {
		require.NotZero(t, r)
		require.False(t, seen[r], "%s is not distinct", want[i])
		seen[r] = true
		require.Equal(t, want[i], r.String())
	}
	require.Equal(t, "Reason(0)", setup.Reason(0).String())
	require.Equal(t, "Reason(99)", setup.Reason(99).String())
}

func TestError_Error(t *testing.T) {
	t.Parallel()
	e := &setup.Error{
		Op:      "workspaces",
		Reason:  setup.Offline,
		Message: "couldn't reach https://secret.example",
		Err:     errors.New("cause-secret"),
	}
	got := e.Error()
	require.Equal(t, "setup: workspaces: Offline", got)
	require.NotContains(t, got, "secret")
}

func TestError_As(t *testing.T) {
	t.Parallel()
	e := &setup.Error{Op: "start clone", Reason: setup.SetupInProgress, Message: "a clone is running"}
	wrapped := fmt.Errorf("web: %w", e)

	var got *setup.Error
	require.ErrorAs(t, wrapped, &got)
	require.Same(t, e, got)
	require.Equal(t, setup.SetupInProgress, got.Reason)
}

func TestError_Unwrap(t *testing.T) {
	t.Parallel()
	e := &setup.Error{Op: "setup state", Reason: setup.Timeout, Err: fmt.Errorf("call: %w", context.DeadlineExceeded)}
	require.ErrorIs(t, e, context.DeadlineExceeded)
	require.NoError(t, (&setup.Error{Op: "setup state", Reason: setup.Internal}).Unwrap())
}
