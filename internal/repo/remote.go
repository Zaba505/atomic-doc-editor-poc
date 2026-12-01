package repo

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// The op of each remote operation, as it appears in an [Error] and in an
// ErrSchema error.
const (
	opClone       = "clone"
	opPush        = "push"
	opRemoteViews = "remote views"
)

// originRemote is the only remote the editor pushes to or lists (design §8.2).
const originRemote = "origin"

// reasonNotRemote is the ErrSchema reason for a remote view list whose source
// is not "remote".
const reasonNotRemote = "the list is not the remote's"

// The stdout markers of a successful push (design §3.7).
const (
	pushUpToDate = "Already up to date"
	pushSummary  = "Push complete:"
	okGlyph      = "✓"
)

// Clone runs exactly `clone --view=<View> --timeout=<s> -- <Project> <Dir>`
// in req.Parent, where <s> is req.RequestTimeout in whole seconds and
// <Project> is req.Project's normalised …/code URL (design §3.5).
//
// It refuses, running nothing, a zero Project, an empty View, a Parent or Dir
// that is not absolute and clean, a Dir that is not directly inside Parent,
// and a RequestTimeout under one second or not a whole number of seconds. No
// refusal repeats the URL, the view or either path. A classified failure's
// Error text does not either, but its [Error.Message] is atomic's own last ✗
// line, which can hold the URL and the directory.
//
// Success is exit 0 alone; stdout is never read, so a clone that prints
// `View '<v>' not found on remote — starting empty` succeeds, and the caller
// detects the missing view afterwards (design §3.7, §4.1). Every failure is
// returned, classified with Op "clone", so the caller can remove a partial
// Dir (D15). A cancelled ctx gives an error for which
// errors.Is(err, context.Canceled) holds.
//
// Clone has no [Repo], because the working copy does not exist yet, and takes
// no lock.
//
// The success output is UNVERIFIED against atomic.storage (docs/design.md
// §3.5 and §3.7); step 2 of the manual checklist (#35) confirms it.
func Clone(ctx context.Context, r Runner, req CloneRequest) error {
	if r == nil {
		return errors.New("repo: clone: runner is nil")
	}
	secs, err := wholeSeconds(opClone, req.RequestTimeout)
	if err != nil {
		return err
	}
	url := req.Project.String()
	switch {
	case url == "":
		return errors.New("repo: clone: project is empty")
	case req.View == "":
		return errors.New("repo: clone: view is empty")
	case strings.IndexByte(req.View, 0) >= 0:
		return errors.New("repo: clone: view contains a NUL byte")
	case !absClean(req.Parent):
		return errors.New("repo: clone: parent must be an absolute, clean path")
	case !absClean(req.Dir):
		return errors.New("repo: clone: dir must be an absolute, clean path")
	case req.Dir == req.Parent || filepath.Dir(req.Dir) != req.Parent:
		return errors.New("repo: clone: dir must be directly inside parent")
	}
	res, err := r.Run(ctx, req.Parent, atomiccli.Command{
		Sub:      []string{"clone"},
		Flags:    []string{"--view=" + req.View, "--timeout=" + secs},
		Operands: []string{url, req.Dir},
	})
	if err != nil {
		return classify(opClone, res, err)
	}
	return nil
}

// Push runs exactly `push --from-view=<View> --to-view=<View> --timeout=<s>
// [--identity=<Identity>] -- origin` in the working copy, holding the Repo's
// mutex for that command only (D21, design §3.5). It never passes --force,
// --dry-run or -n. An empty Identity leaves out --identity, so atomic pushes
// as its default identity: the editor no longer names one (sidecar design
// SD4, §4.6).
//
// It refuses, running nothing, a Remote other than "origin" (design §8.2), an
// empty View, and a RequestTimeout under one second or not a whole number of
// seconds. No refusal repeats the view or the identity. A
// classified failure's Error text does not either, but its [Error.Message] is
// atomic's own last ✗ line, which can hold the remote's URL.
//
// Success is exit 0 alone, and the [PushResult] is read from stdout only:
// atomic prints its stage lines, `✓ Connected` among them, to stderr, and
// `✓ Connected` appears even when the push then fails. UpToDate is set when a
// line ends with "Already up to date"; Summary is the line starting
// "Push complete:", without its "✓ " glyph. A failure is an [*Error] with Op
// "push" and a zero PushResult.
//
// The success output is UNVERIFIED against atomic.storage (docs/design.md
// §3.5 and §3.7); steps 5 and 6 of the manual checklist (#35) confirm it.
func (r *Repo) Push(ctx context.Context, req PushRequest) (PushResult, error) {
	secs, err := wholeSeconds(opPush, req.RequestTimeout)
	if err != nil {
		return PushResult{}, err
	}
	switch {
	case req.Remote != originRemote:
		return PushResult{}, errors.New(`repo: push: the remote must be "origin"`)
	case req.View == "":
		return PushResult{}, errors.New("repo: push: view is empty")
	case strings.IndexByte(req.View, 0) >= 0 || strings.IndexByte(req.Identity, 0) >= 0:
		return PushResult{}, errors.New("repo: push: view or identity contains a NUL byte")
	}
	flags := []string{
		"--from-view=" + req.View,
		"--to-view=" + req.View,
		"--timeout=" + secs,
	}
	if req.Identity != "" {
		flags = append(flags, "--identity="+req.Identity)
	}
	res, err := r.run(ctx, opPush, atomiccli.Command{
		Sub:      []string{"push"},
		Flags:    flags,
		Operands: []string{originRemote},
	})
	if err != nil {
		return PushResult{}, err
	}
	return parsePush(res.Stdout), nil
}

// parsePush reads a successful push's stdout (design §3.7).
func parsePush(stdout []byte) PushResult {
	var p PushResult
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimRightFunc(line, unicode.IsSpace)
		if strings.HasSuffix(line, pushUpToDate) {
			p.UpToDate = true
		}
		rest := strings.TrimLeftFunc(line, unicode.IsSpace)
		rest = strings.TrimPrefix(rest, okGlyph)
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if p.Summary == "" && strings.HasPrefix(rest, pushSummary) {
			p.Summary = rest
		}
	}
	return p
}

// RemoteViews runs exactly `view list --remote=<remote> --json` in the
// working copy, holding the Repo's mutex for that command only, and returns
// the remote's views. Only startup's error path uses it, to say that the view
// asked for does not exist on the remote.
//
// A remote other than "origin" is refused, and atomic is not run (design
// §8.2). A list whose schema_version is not 1, or whose source is not
// "remote", is ErrSchema. A failure is an [*Error] with Op "remote views".
//
// The output is UNVERIFIED against atomic.storage (docs/design.md §3.5).
func (r *Repo) RemoteViews(ctx context.Context, remote string) (ViewList, error) {
	if remote != originRemote {
		return ViewList{}, errors.New(`repo: remote views: the remote must be "origin"`)
	}
	res, err := r.run(ctx, opRemoteViews, atomiccli.Command{
		Sub:   []string{"view", "list"},
		Flags: []string{"--remote=" + remote, "--json"},
	})
	if err != nil {
		return ViewList{}, err
	}
	l, err := decodeViewList(opRemoteViews, res.Stdout)
	if err != nil {
		return ViewList{}, err
	}
	if l.Source != "remote" {
		return ViewList{}, schemaError(opRemoteViews, reasonNotRemote)
	}
	return l, nil
}

// wholeSeconds returns d as atomic's --timeout value. d must be at least one
// second and a whole number of seconds.
func wholeSeconds(op string, d time.Duration) (string, error) {
	if d < time.Second || d%time.Second != 0 {
		return "", errors.New("repo: " + op + ": request timeout must be a whole number of seconds, at least 1s")
	}
	return strconv.FormatInt(int64(d/time.Second), 10), nil
}

// absClean reports whether p is absolute and equal to filepath.Clean(p).
func absClean(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p
}
