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

// lockText is a REPOSITORY error's text when the database is locked: redb
// reports "Database already open. Cannot acquire lock.". The text is
// UNVERIFIED against the sidecar (§4.4), so "lock" is matched as a word, and
// "block" or "clock" do not count.
var lockText = regexp.MustCompile(`(?i)\block(ed|s)?\b|already open`)

// urlInText is a URL inside a REMOTE error's message, where libatomic
// writes the remote's URL as it is configured, credentials included. It runs
// to the next space, quote or angle bracket.
var urlInText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]*`)

// connectFailure is how libatomic's message for a connection that failed
// begins: RemoteError::ConnectionFailed, which it raises at the advertise
// stage, the first that opens a connection.
const connectFailure = "Failed to connect"

// unreadableRemote is the Message of a REMOTE error whose JSON does not parse.
// The text itself is never kept: it can hold the remote's URL.
const unreadableRemote = "the sidecar reported a remote failure the editor could not read"

// remoteFailure is the JSON a REMOTE error carries after its prefix. Its url
// is the remote's URL, which can hold credentials: it is read only to remove
// its userinfo from the message, and never kept.
type remoteFailure struct {
	Stage   string `json:"stage"`
	Variant string `json:"variant"`
	URL     string `json:"url"`
	Message string `json:"message"`
}

// decode turns a failed call's error into a classified [*repo.Error] with
// the given op, following the table of sidecar design §4.4. It never panics
// and logs nothing.
//
// The error's Message is the text after the "atomic:<CODE>:" prefix, or the
// whole status message when it has no prefix, or err's text when err is not
// a gRPC status. Err is err itself, except for REMOTE.
//
// A REMOTE error's JSON holds the remote's URL, which can hold credentials,
// so nothing of the raw text is kept: Message is the JSON's message field,
// or a fixed text when the JSON does not parse, and Err is a status with the
// same code whose message is rebuilt from that Message.
func decode(op string, err error) *repo.Error {
	e := &repo.Error{Op: op, Kind: repo.Internal, Err: err}
	if err == nil {
		return e
	}
	st, ok := status.FromError(err)
	if !ok {
		e.Message = redactURLs(err.Error())
		if errors.Is(err, context.DeadlineExceeded) {
			e.Kind = repo.Timeout
		}
		return e
	}
	e.Message = st.Message()
	if m := codedMessage.FindStringSubmatch(st.Message()); m != nil {
		e.Code, e.Message = m[1], m[2]
	}

	// Redacted first, so that no path below can return the raw text.
	remoteKind := repo.Kind(0)
	if e.Code == "REMOTE" {
		remoteKind = readRemote(e)
		e.Err = status.Error(st.Code(), "atomic:REMOTE: "+e.Message)
	}

	switch {
	case st.Code() == codes.Unavailable:
		e.Kind = repo.Unavailable
	case st.Code() == codes.DeadlineExceeded:
		e.Kind = repo.Timeout
	case st.Code() == codes.Unauthenticated:
		e.Kind = repo.Auth
	case e.Code == "REMOTE":
		e.Kind = remoteKind
	default:
		e.Kind = classifyCode(e)
	}
	// Any message can name a URL, not only REMOTE's, and the UI shows it.
	e.Message = redactURLs(e.Message)
	return e
}

// classifyCode is the part of §4.4's table that reads the prefix's code,
// except REMOTE, which [readRemote] classifies.
func classifyCode(e *repo.Error) repo.Kind {
	text := e.Message
	switch e.Code {
	case "REPOSITORY_NOT_FOUND":
		return repo.NotRepository
	case "REPOSITORY":
		if lockText.MatchString(text) {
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
	case "NOT_FOUND":
		if remoteNotConfigured.MatchString(text) {
			return repo.RemoteNotConfigured
		}
	}
	// The sidecar's own refusals (PERMISSION_DENIED and FAILED_PRECONDITION
	// without a prefix) and anything else: the message is kept for the UI.
	return repo.Internal
}

// readRemote classifies a REMOTE error by the JSON after its prefix, and
// replaces e.Message with the JSON's message field, with every URL in it
// redacted by [redactURLs]. JSON that does not parse is RemoteRejected, with
// a fixed Message.
//
// A remote that can't be reached is Offline: stage "connect", or a
// remote_error at stage "advertise" whose message begins "Failed to
// connect". libatomic's connect stage only builds the HTTP client, so a
// refused or unresolvable connection fails at advertise (§4.4).
//
// The verify stages are checked before the conflict variant: libatomic raises
// verify-patch with variant "conflict", and that is a push the remote did not
// verify (the CLI's PushUnverified), not a divergence.
func readRemote(e *repo.Error) repo.Kind {
	var f remoteFailure
	if err := json.Unmarshal([]byte(e.Message), &f); err != nil {
		e.Message = unreadableRemote
		return repo.RemoteRejected
	}
	e.Message = redactURLs(hideUserinfo(f.Message, f.URL))
	switch {
	case f.Variant == "authentication_failed":
		return repo.Auth
	case f.Stage == "connect":
		return repo.Offline
	case f.Stage == "advertise" && f.Variant == "remote_error" && strings.HasPrefix(f.Message, connectFailure):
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

// redactURLs removes from every URL in s its userinfo, its query and its
// fragment, any of which can hold a credential, and keeps the scheme, host
// and path. The userinfo is everything up to the URL's last '@', wherever it
// is, so that a password holding '/', '?', '#' or '@' is removed whole; a
// path holding an '@' loses what comes before it, which is the safe way to
// be wrong.
func redactURLs(s string) string {
	return urlInText.ReplaceAllStringFunc(s, func(u string) string {
		i := strings.Index(u, "://") + len("://")
		scheme, rest := u[:i], u[i:]
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			rest = rest[at+1:]
		}
		if q := strings.IndexAny(rest, "?#"); q >= 0 {
			rest = rest[:q]
		}
		return scheme + rest
	})
}

// hideUserinfo replaces in message every occurrence of rawURL's userinfo,
// and of its password alone, with "***". It catches what [redactURLs] can't
// see: a URL in the message whose userinfo holds a quote or a space, which
// ends the URL [urlInText] matches before it reaches the '@'.
func hideUserinfo(message, rawURL string) string {
	i := strings.Index(rawURL, "://")
	if i < 0 {
		return message
	}
	rest := rawURL[i+len("://"):]
	at := strings.LastIndexByte(rest, '@')
	if at <= 0 {
		return message
	}
	userinfo := rest[:at]
	message = strings.ReplaceAll(message, userinfo, "***")
	if _, password, ok := strings.Cut(userinfo, ":"); ok && password != "" {
		message = strings.ReplaceAll(message, password, "***")
	}
	return message
}

// internalError is a call that succeeded with a response the client cannot
// use. Its message says why, for the UI.
func internalError(op, message string) *repo.Error {
	return &repo.Error{Op: op, Kind: repo.Internal, Message: message}
}
