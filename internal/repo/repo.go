// Package repo is the editor's vocabulary for what Atomic tells it: project
// URLs, view names, the status, views and changes of a working copy, the
// requests the editor makes of it, and the typed errors those requests can
// end in.
//
// Nothing here starts a process, reads the disk or touches the network.
// internal/atomicrpc speaks to the sidecar in these terms (sidecar design
// §2.3), so every package that consumes this one can be tested against fakes.
package repo

import (
	"errors"
	"time"
)

// ErrInvalidViewName is the error [ValidNewViewName] wraps.
var ErrInvalidViewName = errors.New("repo: invalid view name")

// RecordRequest is one record of the given paths.
//
// Expected is the fence of sidecar design SD15: the [Status.State] the caller
// read just before recording, in the same critical section. The sidecar
// client sends it so that a view moved outside the editor fails with [Stale]
// instead of recording onto the wrong view; empty sends no fence.
//
// It names no identity: the sidecar signs every record with its own (sidecar
// design SD4).
type RecordRequest struct {
	Message  string
	Paths    []string
	Expected string
}

// PushRequest is one push of a view to a remote. It names no identity: the
// sidecar resolves the push credentials itself (sidecar design SD6).
type PushRequest struct {
	Remote, View   string // Remote is "origin"; View is pushed to the view of the same name (D21)
	RequestTimeout time.Duration
}

// PushResult is what a successful push reported.
type PushResult struct {
	UpToDate bool
	Summary  string // the "Push complete: …" line, for display only
}

// Remote is one configured remote of a working copy.
type Remote struct {
	Name    string
	URL     ProjectURL // from ParseRemoteURL; the raw URL is never kept
	Default bool
}

// Change is one recorded change.
type Change struct {
	Hash, Message string
	Authors       []Author
}
