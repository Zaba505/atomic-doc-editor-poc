package repo

import "strconv"

// Kind is the classified outcome of a failed atomic run (design §3.8). The zero
// value is none of them.
type Kind int

// One Kind per outcome of design §3.8, in rule order. Rules 22 and 24 both
// classify as Internal. Unavailable and Stale come from the sidecar client
// (sidecar design §4.4) and follow the CLI's kinds, so that no earlier value
// changes.
const (
	CLIMissing          Kind = iota + 1 // rule 1: the binary is missing
	Timeout                             // rule 2: the context's deadline passed
	MovedWorkingCopy                    // rule 3
	Locked                              // rule 4
	IdentityMissing                     // rule 5
	NothingToRecord                     // rule 6
	ConflictMarkers                     // rule 7
	UnrecordedChanges                   // rule 8
	ViewExists                          // rule 9
	ViewNotFound                        // rule 10
	InvalidArgument                     // rule 11
	NotRepository                       // rule 12
	TargetExists                        // rule 13
	Diverged                            // rule 14
	PushUnverified                      // rule 15
	Conflict                            // rule 16
	RemoteNotConfigured                 // rule 17
	Auth                                // rule 18
	RemoteNotFound                      // rule 19
	Offline                             // rule 20
	RemoteRejected                      // rule 21, "Remote" in §3.8; renamed because of the Remote type
	Internal                            // rules 22 and 24
	Panic                               // rule 23
	Unavailable                         // sidecar §4.4: the sidecar could not be reached
	Stale                               // sidecar §4.4: VIEW_STALE, the view changed outside the editor
)

// String returns the constant's name, such as "Locked", or "Kind(<n>)" for a
// value that is none of them.
func (k Kind) String() string {
	switch k {
	case CLIMissing:
		return "CLIMissing"
	case Timeout:
		return "Timeout"
	case MovedWorkingCopy:
		return "MovedWorkingCopy"
	case Locked:
		return "Locked"
	case IdentityMissing:
		return "IdentityMissing"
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
	case TargetExists:
		return "TargetExists"
	case Diverged:
		return "Diverged"
	case PushUnverified:
		return "PushUnverified"
	case Conflict:
		return "Conflict"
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
	case Panic:
		return "Panic"
	case Unavailable:
		return "Unavailable"
	case Stale:
		return "Stale"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Error is every non-zero exit, classified (section 3.8).
type Error struct {
	Op      string // "record", "push", ...
	Kind    Kind
	Code    string   // e.g. "CHANGE_REJECTED", from "atomic:<CODE>:" in Message
	Message string   // the LAST ✗ line, without the glyph; for the UI only
	Stages  []string // earlier ✗ lines, e.g. "Failed to fetch remote metadata"
	Hint    string   // the "Hint:" text, if any
	Exit    int
	Err     error // the *atomiccli.ExitError, or the runner's error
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
