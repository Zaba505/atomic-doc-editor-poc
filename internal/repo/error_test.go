package repo_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func TestError_Error(t *testing.T) {
	t.Parallel()
	e := &repo.Error{
		Op:      "record",
		Kind:    repo.NothingToRecord,
		Code:    "CHANGE_REJECTED",
		Message: "Nothing to record: secret-msg",
		Stages:  []string{"stage-secret"},
		Hint:    "hint-secret",
		Exit:    1,
		Err:     errors.New("--message=secret-msg -- /home/u/secret.md"),
	}
	got := e.Error()
	require.Equal(t, "repo: record: NothingToRecord (CHANGE_REJECTED, exit 1)", got)
	for _, secret := range []string{"secret-msg", "stage-secret", "hint-secret", "secret.md"} {
		require.NotContains(t, got, secret)
	}
}

func TestError_Error_noCode(t *testing.T) {
	t.Parallel()
	e := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}
	require.Equal(t, "repo: status: Locked (exit 3)", e.Error())
}

func TestError_Unwrap(t *testing.T) {
	t.Parallel()

	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		e := &repo.Error{Op: "push", Kind: repo.Timeout, Err: fmt.Errorf("run: %w", context.DeadlineExceeded)}
		require.ErrorIs(t, e, context.DeadlineExceeded)
	})

	t.Run("path error", func(t *testing.T) {
		t.Parallel()
		pe := &fs.PathError{Op: "dial", Path: "/run/atomicd/atomicd.sock", Err: fs.ErrNotExist}
		e := &repo.Error{Op: "status", Kind: repo.Unavailable, Err: pe}
		require.Same(t, pe, e.Unwrap())

		var got *fs.PathError
		require.ErrorAs(t, e, &got)
		require.Same(t, pe, got)
		require.ErrorIs(t, e, fs.ErrNotExist)
	})

	t.Run("wrapped Error", func(t *testing.T) {
		t.Parallel()
		e := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}
		var got *repo.Error
		require.ErrorAs(t, fmt.Errorf("x: %w", e), &got)
		require.Same(t, e, got)
	})

	t.Run("nil Err", func(t *testing.T) {
		t.Parallel()
		e := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}
		require.NoError(t, e.Unwrap())
	})
}

func TestKind_String(t *testing.T) {
	t.Parallel()
	kinds := []repo.Kind{
		repo.Timeout, repo.Locked, repo.NothingToRecord, repo.ConflictMarkers,
		repo.UnrecordedChanges, repo.ViewExists, repo.ViewNotFound,
		repo.InvalidArgument, repo.NotRepository, repo.Diverged,
		repo.PushUnverified, repo.RemoteNotConfigured, repo.Auth,
		repo.RemoteNotFound, repo.Offline, repo.RemoteRejected, repo.Internal,
		repo.Unavailable, repo.Stale,
	}
	require.Len(t, kinds, 19)

	seen := map[string]bool{}
	for i, k := range kinds {
		require.Equal(t, repo.Kind(i+1), k, "kinds are numbered from 1, in order")
		s := k.String()
		require.NotEmpty(t, s)
		require.NotContains(t, s, "Kind(")
		require.False(t, seen[s], "duplicate String %q", s)
		seen[s] = true
	}

	require.Equal(t, "Locked", repo.Locked.String())
	require.Equal(t, "RemoteRejected", repo.RemoteRejected.String())
	require.Equal(t, "Unavailable", repo.Unavailable.String())
	require.Equal(t, "Stale", repo.Stale.String())
	require.Equal(t, "Kind(0)", repo.Kind(0).String())
	require.Equal(t, "Kind(20)", repo.Kind(20).String())
	require.Equal(t, "Kind(-1)", repo.Kind(-1).String())
}

func TestSentinels(t *testing.T) {
	t.Parallel()
	require.EqualError(t, repo.ErrInvalidViewName, "repo: invalid view name")
}
