package app

import (
	"crypto/rand"
	"os"
	"time"

	"github.com/z5labs/bedrock/host"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// This file is the OS edge. It is the only non-test file in the module that
// names crypto/rand, time.Now, os.OpenRoot, host.IPNetwork{} or
// host.OSFilesystem{}, or that builds an atomiccli.OSRunner.

var _ Files = host.OSFilesystem{}

// OSRoots opens roots on the real filesystem with [os.OpenRoot].
type OSRoots struct{}

// OpenRoot opens dir as an [os.Root].
func (OSRoots) OpenRoot(dir string) (*os.Root, error) {
	return os.OpenRoot(dir)
}

// OSHost returns the Host backed by the real machine: its network and
// filesystem, os.OpenRoot, atomic run as a child process with a 10 s wait
// delay and 16 MiB of output kept per stream, crypto/rand.Reader and
// time.Now.
func OSHost() Host {
	return Host{
		IPNetwork: host.IPNetwork{},
		Files:     host.OSFilesystem{},
		Roots:     OSRoots{},
		Programs:  atomiccli.OSRunner{WaitDelay: 10 * time.Second, MaxOutput: 16 << 20},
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
