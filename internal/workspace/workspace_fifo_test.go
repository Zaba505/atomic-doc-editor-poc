//go:build linux || darwin

package workspace_test

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

func TestLstatChain_fifo(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	require.NoError(t, syscall.Mkfifo(filepath.Join(root.Name(), "fifo"), 0o600))
	w := newWorkspace(t, root, 1<<20, 100)
	p := mustPath(t, "fifo")

	_, err := w.Read(p)
	require.ErrorIs(t, err, workspace.ErrNotRegular)
	_, err = w.Write(p, "", "x")
	require.ErrorIs(t, err, workspace.ErrNotRegular)
	_, err = w.Stat(p)
	require.ErrorIs(t, err, workspace.ErrNotRegular)

	l, err := w.List()
	require.NoError(t, err)
	require.Empty(t, l.Entries, "a FIFO is not listed")
}
