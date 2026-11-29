package editor

import (
	"strconv"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// Reason is why a [Refusal] said no (§2.3). The zero value is none of them.
type Reason int

// The reasons of §2.3, in its order.
const (
	Busy Reason = iota + 1
	ViewChanged
	Stale
	Dirty
	NotEditable
	NotRecordable
	NothingSelected
	EmptyFile
	ConflictMarkers
	NothingToRecord
	NoIdentity
	InvalidViewName
	ViewExists
	ViewNotFound
	Diverged
	RemoteRejected
	Auth
	RemoteNotFound
	Offline
	Locked
	PushFailed // a push atomic couldn't verify, or that conflicted (§3.8, §7)
)

// String returns the constant's name, such as "Busy", or "Reason(<n>)" for a
// value that is none of them.
func (r Reason) String() string {
	switch r {
	case Busy:
		return "Busy"
	case ViewChanged:
		return "ViewChanged"
	case Stale:
		return "Stale"
	case Dirty:
		return "Dirty"
	case NotEditable:
		return "NotEditable"
	case NotRecordable:
		return "NotRecordable"
	case NothingSelected:
		return "NothingSelected"
	case EmptyFile:
		return "EmptyFile"
	case ConflictMarkers:
		return "ConflictMarkers"
	case NothingToRecord:
		return "NothingToRecord"
	case NoIdentity:
		return "NoIdentity"
	case InvalidViewName:
		return "InvalidViewName"
	case ViewExists:
		return "ViewExists"
	case ViewNotFound:
		return "ViewNotFound"
	case Diverged:
		return "Diverged"
	case RemoteRejected:
		return "RemoteRejected"
	case Auth:
		return "Auth"
	case RemoteNotFound:
		return "RemoteNotFound"
	case Offline:
		return "Offline"
	case Locked:
		return "Locked"
	case PushFailed:
		return "PushFailed"
	}
	return "Reason(" + strconv.Itoa(int(r)) + ")"
}

// Refusal is an expected "no" that the UI re-renders. Any other error a
// Service method returns is a failure for the ErrorPage.
//
// Find one with errors.As and switch on Reason. Refusal has no Unwrap: when
// atomic itself refused, its error is in Atomic.
type Refusal struct {
	Reason  Reason
	Message string      // for the UI; never in Error
	Entries []Blocker   // the paths behind a Dirty, NotRecordable, EmptyFile or ConflictMarkers refusal, or a push's unrecorded entries, each with advice
	Atomic  *repo.Error // when atomic itself refused
	Current *OpenFile   // Stale only: the file as it is on disk now
}

// Error returns "editor: <reason>". It never contains Message, a path, a
// Blocker or atomic's text, because it is logged.
func (r *Refusal) Error() string { return "editor: " + r.Reason.String() }

// Blocker is one status entry behind a refusal, with advice for the user.
type Blocker struct{ Path, Code, Advice string }
