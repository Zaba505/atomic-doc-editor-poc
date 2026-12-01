package app

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"time"

	"github.com/z5labs/bedrock/host"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
)

// This file is the OS edge. It is the only non-test file in the module that
// names crypto/rand, time.Now, os.OpenRoot, net.Dialer, host.IPNetwork{} or
// host.OSFilesystem{}.

var (
	_ Files            = host.OSFilesystem{}
	_ atomicrpc.Dialer = OSSockets{}
)

// OSRoots opens roots on the real filesystem with [os.OpenRoot].
type OSRoots struct{}

// OpenRoot opens dir as an [os.Root].
func (OSRoots) OpenRoot(dir string) (*os.Root, error) {
	return os.OpenRoot(dir)
}

// OSSockets dials Unix sockets on the real machine.
type OSSockets struct{}

// DialUnix connects to the Unix socket at path with a zero [net.Dialer],
// until ctx ends.
func (OSSockets) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

// OSHost returns the Host backed by the real machine: its network and
// filesystem, os.OpenRoot, Unix sockets dialled with a net.Dialer,
// crypto/rand.Reader and time.Now.
func OSHost() Host {
	return Host{
		IPNetwork: host.IPNetwork{},
		Files:     host.OSFilesystem{},
		Roots:     OSRoots{},
		Sockets:   OSSockets{},
		Random:    rand.Reader,
		Now:       time.Now,
	}
}

// Acquire returns OSHost and the error from its check. It is the host
// acquirer the program's main hands to humus.
func Acquire() (Host, error) {
	h := OSHost()
	return h, h.check()
}
