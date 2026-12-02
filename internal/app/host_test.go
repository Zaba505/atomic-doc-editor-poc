package app

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/host/hosttest"
)

var _ Files = (*hosttest.Filesystem)(nil)

// noSockets is a Sockets whose every dial fails.
type noSockets struct{}

func (noSockets) DialUnix(context.Context, string) (net.Conn, error) {
	return nil, errors.New("no sockets in this test")
}

func testHost(t *testing.T) Host {
	t.Helper()
	h := hosttest.New(t)
	fixed := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	return Host{
		IPNetwork: h,
		Files:     h.Filesystem(),
		Roots:     OSRoots{},
		Sockets:   noSockets{},
		Random:    rand.NewChaCha8([32]byte{1}),
		Now:       func() time.Time { return fixed },
		Sleep:     func(context.Context, time.Duration) error { return nil },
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
		{"Sockets", func(h *Host) { h.Sockets = nil }},
		{"Random", func(h *Host) { h.Random = nil }},
		{"Now", func(h *Host) { h.Now = nil }},
		{"Sleep", func(h *Host) { h.Sleep = nil }},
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
		require.EqualError(t, err, "app: host is missing IPNetwork, Files, Roots, Sockets, Random, Now, Sleep")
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
	require.Equal(t, OSSockets{}, h.Sockets)
	require.NotNil(t, h.Sleep)
}

// TestOSSleep is the OS host's pause: it returns nil once d has passed, and
// ctx's error at once when ctx ends first.
func TestOSSleep(t *testing.T) {
	t.Parallel()

	t.Run("d passes", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, OSSleep(t.Context(), time.Millisecond))
	})

	t.Run("ctx ends first", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, OSSleep(ctx, time.Hour), context.Canceled)
	})
}

// TestOSSocketsDialUnix dials a socket that doesn't exist, in the test's
// own directory: the dial is of a Unix socket at exactly that path, and
// its failure comes back.
func TestOSSocketsDialUnix(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "atomicd.sock")
	conn, err := OSSockets{}.DialUnix(t.Context(), path)
	require.Nil(t, conn)
	var opErr *net.OpError
	require.ErrorAs(t, err, &opErr)
	require.Equal(t, "unix", opErr.Net)
	require.Equal(t, path, opErr.Addr.String())
	require.ErrorIs(t, err, syscall.ENOENT)
}

func TestOSRootsOpenRoot(t *testing.T) {
	t.Parallel()
	root, err := OSRoots{}.OpenRoot(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, root.Close())
}
