// Package app is the editor's program edge: the Host it runs on, the
// settings it reads from the DOCEDIT_* environment variables, and Init, which
// wires every other package together into the HTTPS Service main runs.
//
// The Host is the one place where the real network, disk, sidecar socket,
// random source, clock and timer are named. os.go builds the OS-backed Host; every other
// file, and every other package, takes those parts as arguments, so a test
// passes in fakes and runs without the real machine.
package app

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
)

// Files is the part of a filesystem the editor uses outside the working
// copy's root: finding the working directory, for a relative
// DOCEDIT_WORKDIR. host.OSFilesystem{} and hosttest's *Filesystem implement
// it.
type Files interface {
	Getwd() (string, error)
}

// Roots opens an [os.Root] over a directory, so that the working copy's
// files are read and written through it and never by path.
type Roots interface {
	OpenRoot(dir string) (*os.Root, error)
}

// Host is everything outside the process the editor reaches. It embeds
// humus.IPNetwork on purpose, as humus.Host does, so that it is a
// humus.Network and an httpserver.Network.
//
// Every field is required. Nothing fills in a missing one: [Acquire] and
// the tests call check, which names every nil field.
type Host struct {
	humus.IPNetwork

	// Files is the filesystem outside the working copy's root.
	Files Files
	// Roots opens the working copy's root.
	Roots Roots
	// Sockets dials the sidecar's Unix socket (sidecar design SD10).
	Sockets atomicrpc.Dialer
	// Random is the source of the session token and the certificate's
	// serial number. Only OSHost uses the system's secure random source.
	Random io.Reader
	// Now is the clock of the certificate's validity window and the
	// editor. Only OSHost uses the wall clock.
	Now func() time.Time
	// Sleep pauses for d, or until ctx ends, whichever is first, and
	// returns ctx's error in the second case. Startup pauses with it
	// between two tries to reach the sidecar (sidecar design §12.8). Only
	// OSHost uses a real timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

var (
	_ humus.Network      = Host{}
	_ httpserver.Network = Host{}
)

// check names every nil field of h in one error, or returns nil when every
// field is set. It never fills in a default.
func (h Host) check() error {
	var missing []string
	if h.IPNetwork == nil {
		missing = append(missing, "IPNetwork")
	}
	if h.Files == nil {
		missing = append(missing, "Files")
	}
	if h.Roots == nil {
		missing = append(missing, "Roots")
	}
	if h.Sockets == nil {
		missing = append(missing, "Sockets")
	}
	if h.Random == nil {
		missing = append(missing, "Random")
	}
	if h.Now == nil {
		missing = append(missing, "Now")
	}
	if h.Sleep == nil {
		missing = append(missing, "Sleep")
	}
	if len(missing) == 0 {
		return nil
	}
	return errors.New("app: host is missing " + strings.Join(missing, ", "))
}
