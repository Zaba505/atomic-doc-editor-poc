package app

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/host/hosttest"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

var _ Files = (*hosttest.Filesystem)(nil)

func testHost(t *testing.T) Host {
	t.Helper()
	h := hosttest.New(t)
	fixed := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	return Host{
		IPNetwork: h,
		Files:     h.Filesystem(),
		Roots:     OSRoots{},
		Programs: atomiccli.RunnerFunc(func(context.Context, atomiccli.Cmd) (atomiccli.Result, error) {
			return atomiccli.Result{}, nil
		}),
		Random: rand.NewChaCha8([32]byte{1}),
		Now:    func() time.Time { return fixed },
	}
}

func TestHostCheck(t *testing.T) {
	t.Parallel()

	t.Run("complete", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, testHost(t).check())
	})

	for _, tc := range []struct {
		field string
		clear func(*Host)
	}{
		{"IPNetwork", func(h *Host) { h.IPNetwork = nil }},
		{"Files", func(h *Host) { h.Files = nil }},
		{"Roots", func(h *Host) { h.Roots = nil }},
		{"Programs", func(h *Host) { h.Programs = nil }},
		{"Random", func(h *Host) { h.Random = nil }},
		{"Now", func(h *Host) { h.Now = nil }},
	} {
		t.Run("without "+tc.field, func(t *testing.T) {
			t.Parallel()
			h := testHost(t)
			tc.clear(&h)
			err := h.check()
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.field)
		})
	}

	t.Run("names every missing field at once", func(t *testing.T) {
		t.Parallel()
		err := Host{}.check()
		require.EqualError(t, err, "app: host is missing IPNetwork, Files, Roots, Programs, Random, Now")
	})

	t.Run("fills in nothing", func(t *testing.T) {
		t.Parallel()
		h := Host{}
		require.Error(t, h.check())
		require.Equal(t, Host{}, h)
	})
}

func TestAcquire(t *testing.T) {
	t.Parallel()
	h, err := Acquire()
	require.NoError(t, err)
	require.Equal(t, atomiccli.OSRunner{WaitDelay: 10 * time.Second, MaxOutput: 16 << 20}, h.Programs)
}

func TestOSRootsOpenRoot(t *testing.T) {
	t.Parallel()
	root, err := OSRoots{}.OpenRoot(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, root.Close())
}
