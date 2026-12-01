// Package repo is the editor's vocabulary for what atomic tells it: project
// URLs, view names, the JSON documents atomic prints, the typed errors an
// atomic run can end in, and the typed calls that run atomic on a working
// copy.
//
// Nothing here starts a process, reads the disk or touches the network
// itself. Atomic is run only through the [Runner] a caller passes in, so every
// package that consumes this one can be tested against fakes.
package repo

import (
	"errors"
	"time"
)

var (
	ErrNoIdentity       = errors.New("repo: no default Atomic identity")
	ErrIdentityNotFound = errors.New("repo: Atomic identity not found")
	ErrInvalidViewName  = errors.New("repo: invalid view name")
	ErrSchema           = errors.New("repo: unexpected atomic output") // schema_version != 1, missing fields, unparsable header
)

// CloneRequest is one clone of a project into a new working copy.
type CloneRequest struct {
	Project        ProjectURL
	View           string        // DOCEDIT_VIEW
	Parent, Dir    string        // absolute; Dir must not exist; the command runs in Parent
	RequestTimeout time.Duration // atomic --timeout, in whole seconds
}

// RecordRequest is one record of the given paths under an identity.
//
// Expected is the fence of sidecar design SD15: the [Status.State] the caller
// read just before recording, in the same critical section. The sidecar
// client sends it so that a view moved outside the editor fails with [Stale]
// instead of recording onto the wrong view; empty sends no fence. The CLI
// adapter ignores it.
type RecordRequest struct {
	Identity, Message string
	Paths             []string
	Expected          string
}

// PushRequest is one push of a view to a remote.
type PushRequest struct {
	Remote, View, Identity string // Remote is "origin"; View goes to --from-view and --to-view (D21)
	RequestTimeout         time.Duration
}

// PushResult is what a successful push reported.
type PushResult struct {
	UpToDate bool
	Summary  string // the "Push complete: …" line from stdout, for display only
}

// Remote is one configured remote of a working copy.
type Remote struct {
	Name    string
	URL     ProjectURL // from ParseRemoteURL; the raw line is never kept
	Default bool
}

// Change is one recorded change.
type Change struct {
	Hash, Message string
	Authors       []Author
}

// Identity is one Atomic identity on this machine.
type Identity struct{ Name, Email, ID, Type, Usage string }
