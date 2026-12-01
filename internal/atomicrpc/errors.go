package atomicrpc

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// codedMessage is a libatomic handler's error message: "atomic:<CODE>: <text>",
// where <CODE> is an ErrorCode name (sidecar design §4.4, W12).
var codedMessage = regexp.MustCompile(`(?s)\Aatomic:([A-Z_]+):[ ]?(.*)\z`)

// remoteNotConfigured is the text of NOT_FOUND when the remote the call named
// is not configured.
var remoteNotConfigured = regexp.MustCompile(`\A[Rr]emote '[^']*' not found\z`)

// remoteFailure is the JSON a REMOTE error carries after its prefix. Its url
// is never read: it is the remote's URL, which can hold credentials.
type remoteFailure struct {
	Stage   string `json:"stage"`
	Variant string `json:"variant"`
	Message string `json:"message"`
}

// decode turns a failed call's error into a classified [*repo.Error] with
// the given op, following the table of sidecar design §4.4. Err is err
// itself. It never panics and logs nothing.
//
// The error's Message is the text after the "atomic:<CODE>:" prefix, or the
// whole status message when it has no prefix. For REMOTE it is the message
// field of the JSON; the JSON's url is dropped.
func decode(op string, err error) *repo.Error {
	e := &repo.Error{Op: op, Kind: repo.Internal, Err: err}
	if err == nil {
		return e
	}
	if errors.Is(err, context.DeadlineExceeded) {
		e.Kind = repo.Timeout
		return e
	}

	st, ok := status.FromError(err)
	if !ok {
		return e
	}
	e.Message = st.Message()
	if m := codedMessage.FindStringSubmatch(st.Message()); m != nil {
		e.Code, e.Message = m[1], m[2]
	}

	switch st.Code() {
	case codes.Unavailable:
		e.Kind = repo.Unavailable
		return e
	case codes.DeadlineExceeded:
		e.Kind = repo.Timeout
		return e
	case codes.Unauthenticated:
		e.Kind = repo.Auth
		return e
	}

	e.Kind = classifyCode(e)
	return e
}

// classifyCode is the part of §4.4's table that reads the prefix's code. It
// may rewrite e.Message, for REMOTE.
func classifyCode(e *repo.Error) repo.Kind {
	text := e.Message
	switch e.Code {
	case "REPOSITORY_NOT_FOUND":
		return repo.NotRepository
	case "REPOSITORY":
		if mentionsLock(text) {
			return repo.Locked
		}
	case "CHANGE_REJECTED":
		switch {
		case strings.Contains(text, "Nothing to record"):
			return repo.NothingToRecord
		case strings.Contains(text, "conflict markers"):
			return repo.ConflictMarkers
		}
	case "VIEW_STALE":
		return repo.Stale
	case "PRECONDITION_FAILED":
		if strings.Contains(text, "unrecorded changes") {
			return repo.UnrecordedChanges
		}
	case "VIEW":
		switch {
		case strings.Contains(text, "already exists"):
			return repo.ViewExists
		case strings.Contains(text, "not found"):
			return repo.ViewNotFound
		}
	case "INVALID_ARGUMENT":
		return repo.InvalidArgument
	case "REMOTE":
		return classifyRemote(e)
	case "NOT_FOUND":
		if remoteNotConfigured.MatchString(text) {
			return repo.RemoteNotConfigured
		}
	}
	// The sidecar's own refusals (PERMISSION_DENIED and FAILED_PRECONDITION
	// without a prefix) and anything else: the message is kept for the UI.
	return repo.Internal
}

// mentionsLock reports whether a REPOSITORY error's text is about the
// database being locked: redb reports "Database already open. Cannot acquire
// lock.". The text is UNVERIFIED against the sidecar (§4.4).
func mentionsLock(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "lock") || strings.Contains(lower, "already open")
}

// classifyRemote classifies a REMOTE error by the JSON after its prefix, and
// replaces e.Message with the JSON's message. JSON that does not parse is
// RemoteRejected, with the text kept.
//
// The verify stages are checked before the conflict variant: libatomic raises
// verify-patch with variant "conflict", and that is a push the remote did not
// verify (the CLI's PushUnverified), not a divergence.
func classifyRemote(e *repo.Error) repo.Kind {
	var f remoteFailure
	if err := json.Unmarshal([]byte(e.Message), &f); err != nil {
		return repo.RemoteRejected
	}
	e.Message = f.Message
	switch {
	case f.Variant == "authentication_failed":
		return repo.Auth
	case f.Stage == "connect":
		return repo.Offline
	case f.Stage == "verify" || f.Stage == "verify-union" || f.Stage == "verify-patch":
		return repo.PushUnverified
	case f.Variant == "conflict":
		return repo.Diverged
	case f.Variant == "remote_error" && strings.Contains(strings.ToLower(f.Message), "not found"):
		return repo.RemoteNotFound
	}
	return repo.RemoteRejected
}

// internalError is a call that succeeded with a response the client cannot
// use. Its message says why, for the UI.
func internalError(op, message string) *repo.Error {
	return &repo.Error{Op: op, Kind: repo.Internal, Message: message}
}
