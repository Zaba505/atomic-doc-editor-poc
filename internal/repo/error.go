package repo

import "strconv"

// Kind is the classified outcome of a failed call to the sidecar (sidecar
// design §4.4). The zero value is none of them.
type Kind int

// One Kind per row of sidecar design §4.4. internal/atomicrpc's decoder
// produces every one of them, and internal/bootstrap reads NotRepository.
const (
	Timeout             Kind = iota + 1 // the context's deadline passed, or gRPC DeadlineExceeded
	Locked                              // the repository is locked
	NothingToRecord                     // CHANGE_REJECTED: nothing to record
	ConflictMarkers                     // CHANGE_REJECTED: a file holds conflict markers
	UnrecordedChanges                   // PRECONDITION_FAILED: the working copy has unrecorded changes
	ViewExists                          // VIEW: the view already exists
	ViewNotFound                        // VIEW: no view of that name
	InvalidArgument                     // INVALID_ARGUMENT, or a request the client refused to send
	NotRepository                       // REPOSITORY_NOT_FOUND: no working copy there
	Diverged                            // REMOTE conflict: the remote has changes the view lacks
	PushUnverified                      // REMOTE verify: the push could not be verified
	RemoteNotConfigured                 // NOT_FOUND: no remote named origin
	Auth                                // the remote refused the credentials, or the sidecar has none
	RemoteNotFound                      // REMOTE: the remote has no such project
	Offline                             // REMOTE connect: the remote could not be reached
	RemoteRejected                      // REMOTE, otherwise; "Remote" in design §3.8, renamed because of the Remote type
	Internal                            // anything else
	Unavailable                         // the sidecar could not be reached
	Stale                               // VIEW_STALE: the view changed outside the editor
)

// String returns the constant's name, such as "Locked", or "Kind(<n>)" for a
// value that is none of them.
func (k Kind) String() string {
	switch k {
	case Timeout:
		return "Timeout"
	case Locked:
		return "Locked"
	case NothingToRecord:
		return "NothingToRecord"
	case ConflictMarkers:
		return "ConflictMarkers"
	case UnrecordedChanges:
		return "UnrecordedChanges"
	case ViewExists:
		return "ViewExists"
	case ViewNotFound:
		return "ViewNotFound"
	case InvalidArgument:
		return "InvalidArgument"
	case NotRepository:
		return "NotRepository"
	case Diverged:
		return "Diverged"
	case PushUnverified:
		return "PushUnverified"
	case RemoteNotConfigured:
		return "RemoteNotConfigured"
	case Auth:
		return "Auth"
	case RemoteNotFound:
		return "RemoteNotFound"
	case Offline:
		return "Offline"
	case RemoteRejected:
		return "RemoteRejected"
	case Internal:
		return "Internal"
	case Unavailable:
		return "Unavailable"
	case Stale:
		return "Stale"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Error is every failed call to the sidecar, classified (sidecar design
// §4.4). The sidecar sends no stages, hint or exit status, so
// internal/atomicrpc leaves Stages, Hint and Exit empty; the web UI still
// shows them when they are set.
type Error struct {
	Op      string // "record", "push", ...
	Kind    Kind
	Code    string   // e.g. "CHANGE_REJECTED", from "atomic:<CODE>:" in the sidecar's message
	Message string   // for the UI only
	Stages  []string // earlier steps that failed, e.g. "Failed to fetch remote metadata"
	Hint    string   // a hint, if any
	Exit    int
	Err     error // the cause, such as the gRPC status error
}

// Error returns "repo: <op>: <kind> (<code>, exit <n>)", or
// "repo: <op>: <kind> (exit <n>)" when Code is empty. It never contains
// Message, Stages, Hint, the text of Err, paths or argv, because it is logged.
func (e *Error) Error() string {
	s := "repo: " + e.Op + ": " + e.Kind.String() + " ("
	if e.Code != "" {
		s += e.Code + ", "
	}
	return s + "exit " + strconv.Itoa(e.Exit) + ")"
}

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }
