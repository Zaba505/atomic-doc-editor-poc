package setup

import "strconv"

// Reason is the classified outcome of a failed setup call, or of a failed
// clone (sidecar design §12.2). The zero value is none of them.
type Reason int

// One Reason per row of §12.2's tables, then the two the client adds itself.
const (
	NotConfigured     Reason = iota + 1 // a repository method before the sidecar is Ready
	SetupInProgress                     // StartClone while a clone is running
	AlreadyConfigured                   // StartClone once the sidecar is Ready
	InvalidArgument                     // a slug or view name the sidecar refused
	Config                              // config.toml, the server profile or the identity can't be used
	Auth                                // atomic.storage refused the identity, or there is no usable key
	Offline                             // atomic.storage could not be reached
	NotFound                            // the workspace, project or view isn't on the remote
	Remote                              // any other refusal from atomic.storage
	Timeout                             // the clone took too long, or the call's deadline passed
	Clone                               // the clone failed in the sidecar
	Interrupted                         // the sidecar stopped during a clone
	Unavailable                         // the sidecar itself could not be reached
	Internal                            // anything else
)

// String returns the constant's name, such as "Offline", or "Reason(<n>)"
// for a value that is none of them.
func (r Reason) String() string {
	switch r {
	case NotConfigured:
		return "NotConfigured"
	case SetupInProgress:
		return "SetupInProgress"
	case AlreadyConfigured:
		return "AlreadyConfigured"
	case InvalidArgument:
		return "InvalidArgument"
	case Config:
		return "Config"
	case Auth:
		return "Auth"
	case Offline:
		return "Offline"
	case NotFound:
		return "NotFound"
	case Remote:
		return "Remote"
	case Timeout:
		return "Timeout"
	case Clone:
		return "Clone"
	case Interrupted:
		return "Interrupted"
	case Unavailable:
		return "Unavailable"
	case Internal:
		return "Internal"
	}
	return "Reason(" + strconv.Itoa(int(r)) + ")"
}

// Error is a failed setup call, classified (sidecar design §12.2, §12.8).
// Use errors.As to find one in an error chain.
type Error struct {
	Op      string // "setup state", "workspaces", ...
	Reason  Reason
	Message string // the sidecar's text, for the UI only
	Err     error  // the cause, such as the gRPC status error
}

// Error returns "setup: <op>: <reason>". It never contains Message or the
// text of Err, because it is logged.
func (e *Error) Error() string {
	return "setup: " + e.Op + ": " + e.Reason.String()
}

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }
