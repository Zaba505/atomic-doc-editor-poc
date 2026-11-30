package repo

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"strings"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// atomicCode finds the "atomic:<CODE>:" prefix that atomic puts on the
// message of a coded error (section 3.8).
var atomicCode = regexp.MustCompile(`atomic:([A-Z_]+):`)

// remoteNotConfigured is rule 17's match.
var remoteNotConfigured = regexp.MustCompile(`Remote '[^']*' not found`)

const (
	failGlyph  = "✗"
	hintPrefix = "Hint:"
)

// parseStderr splits atomic's stderr into the last ✗ line, the earlier ✗ lines and the Hint text.
//
// A ✗ line is a line whose text, after leading whitespace, starts with "✗"; its
// text is what follows the glyph, trimmed. hint is the text after "Hint:" on
// the first line starting with it. With exit 2 and no ✗ line, message is the
// argument parser's block: stderr trimmed, its lines joined with "\n".
func parseStderr(stderr []byte, exit int) (message string, stages []string, hint string) {
	text := strings.ReplaceAll(string(stderr), "\r\n", "\n")
	var fails []string
	hintSeen := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeftFunc(line, isSpace)
		if rest, ok := strings.CutPrefix(trimmed, failGlyph); ok {
			fails = append(fails, strings.TrimSpace(rest))
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, hintPrefix); ok && !hintSeen {
			hint = strings.TrimSpace(rest)
			hintSeen = true
		}
	}

	if len(fails) > 0 {
		message = fails[len(fails)-1]
		stages = fails[:len(fails)-1]
		return message, stages, hint
	}
	if exit == 2 {
		lines := strings.Split(strings.TrimSpace(text), "\n")
		for i, l := range lines {
			lines[i] = strings.TrimRightFunc(l, isSpace)
		}
		message = strings.Join(lines, "\n")
	}
	return message, nil, hint
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f'
}

// classify turns a failed Client.Run into a classified error; it returns nil when runErr is nil.
//
// It follows the ordered rules of section 3.8, and logs nothing.
func classify(op string, res atomiccli.Result, runErr error) *Error {
	if runErr == nil {
		return nil
	}

	exit := -1
	var exitErr *atomiccli.ExitError
	isExit := errors.As(runErr, &exitErr)
	if isExit {
		exit = exitErr.Code
	}

	message, stages, hint := parseStderr(res.Stderr, exit)
	code := ""
	if m := atomicCode.FindStringSubmatch(message); m != nil {
		code = m[1]
	}

	e := &Error{
		Op:      op,
		Code:    code,
		Message: message,
		Stages:  stages,
		Hint:    hint,
		Exit:    exit,
		Err:     runErr,
	}

	switch {
	case errors.Is(runErr, fs.ErrNotExist):
		e.Kind = CLIMissing
	case errors.Is(runErr, context.DeadlineExceeded):
		e.Kind = Timeout
	case !isExit:
		e.Kind = Internal
	default:
		e.Kind = classifyExit(exit, code, append([]string{message}, stages...))
	}
	return e
}

// classifyExit is rules 3 to 24 of section 3.8 for a run that exited with
// exit. lines is the message and every stage.
func classifyExit(exit int, code string, lines []string) Kind {
	// anyLine reports whether some line contains one of subs.
	anyLine := func(subs ...string) bool {
		for _, l := range lines {
			for _, s := range subs {
				if strings.Contains(l, s) {
					return true
				}
			}
		}
		return false
	}

	// Rule 14's match, at exit 3.
	diverged := []string{
		"exists on the remote with a different identity",
		"has diverged",
		"is not a prefix of local log",
		"is longer than local log",
		"differs: local '",
	}
	// Rule 15's match, at exits 3 and 4.
	pushUnverified := []string{
		"does not contain proposed patch",
		"remote verification failed",
		"remote union is incomplete",
	}

	switch {
	case anyLine("different canonical location"):
		return MovedWorkingCopy
	case anyLine("Database already open"):
		return Locked
	case anyLine("Identity not found", "does not match any identity"):
		return IdentityMissing
	}

	switch exit {
	case 1:
		switch {
		case code == "CHANGE_REJECTED" && anyLine("Nothing to record"):
			return NothingToRecord
		case code == "CHANGE_REJECTED" && anyLine("conflict markers"):
			return ConflictMarkers
		case code == "PRECONDITION_FAILED" && anyLine("unrecorded changes"):
			return UnrecordedChanges
		case code == "VIEW" && anyLine("already exists"):
			return ViewExists
		case code == "VIEW" && anyLine("not found"):
			return ViewNotFound
		case code == "INVALID_ARGUMENT":
			return InvalidArgument
		}
	case 2:
		return InvalidArgument
	case 3:
		switch {
		case anyLine("Not in an Atomic repository"):
			return NotRepository
		case anyLine("Repository already exists"):
			return TargetExists
		case anyLine(diverged...):
			return Diverged
		case anyLine(pushUnverified...):
			return PushUnverified
		}
		return Conflict
	case 4:
		switch {
		case anyLine(pushUnverified...):
			return PushUnverified
		case anyMatch(lines, remoteNotConfigured):
			return RemoteNotConfigured
		case anyLine("Authentication failed"):
			return Auth
		case anyLine("HTTP error 404", "Repository not found", "Remote returned 'not found'"):
			return RemoteNotFound
		case anyLine("Failed to connect"):
			return Offline
		}
		return RemoteRejected
	case 134:
		return Panic
	}
	// Rule 22 (exit 128, anything else), rule 24 (any other exit) and an exit
	// 1 that no rule from 6 to 11 matched.
	return Internal
}

func anyMatch(lines []string, re *regexp.Regexp) bool {
	for _, l := range lines {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}
