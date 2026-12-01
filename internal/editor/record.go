package editor

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// RecordRequest is one submission of the changes panel: the form's view, the
// user's message and the files they ticked.
type RecordRequest struct {
	View, Message string
	Paths         []workspace.Path
}

// Recorded is what a successful [Service.Record] recorded.
type Recorded struct {
	Hash     string        // repo.Change.Hash, in full
	Message  string        // the request's message, unchanged
	View     string        // status.View when the record ran
	Identity repo.Identity // the effective identity that signed it
	Paths    []workspace.Path
}

// The messages of the refusals Record gives (§7).
const (
	nothingSelectedMessage = "select at least one file to record"
	noIdentityMessage      = "no Atomic identity; recording and pushing are disabled"
	notRecordableMessage   = "these files can't be recorded here:"
	emptyFileMessage       = "Atomic 0.22.1 can record emptying a file as deleting it; keep at least one line"
	conflictMarkersMessage = "resolve the conflict markers in these files, then record:"
	nothingToRecordMessage = "the selected files match their recorded versions"
)

// The advice a Record blocker gives that the changes panel's classifier
// doesn't.
const (
	adviceNothingUnrecorded = "no unrecorded changes"
	adviceNotRegularText    = "not a regular text file: record it with the CLI"
)

// conflictMarker opens a line that atomic writes into a conflicted file
// (§5.3).
const conflictMarker = ">>>>>>>"

// failure is a failure of Record, PushPlan or Push. Its Error names only the
// operation, the stage that failed and, when there is one, the *repo.Error's
// own Error, which holds no message, path, identity or URL; it never includes
// the text of any other error, because hypermedia logs it (§8.2). Unwrap
// returns the cause.
type failure struct {
	op, stage string
	err       error
}

func (f *failure) Error() string {
	s := "editor: " + f.op + ": " + f.stage
	var re *repo.Error
	if errors.As(f.err, &re) {
		s += ": " + re.Error()
	}
	return s
}

func (f *failure) Unwrap() error { return f.err }

// redact returns err unchanged when it is a *Refusal or nil, and otherwise
// as a failure of op at stage.
func redact(op, stage string, err error) error {
	var ref *Refusal
	if err == nil || errors.As(err, &ref) {
		return err
	}
	return &failure{op: op, stage: stage, err: err}
}

// Record records exactly req.Paths as one Atomic change, signed by the
// effective identity, following §5.4 (Record a change). It refuses, calling
// nothing after the refusing gate: a busy semaphore; a form from another
// view; an empty selection; no effective identity; and any selected file
// that isn't recordable (§5.3), naming each such file. A path given twice is
// recorded once.
//
// Its reads run under ctx with CLITimeout. The record itself runs under the
// service's lifetime with CLITimeout, so that closing the tab never stops
// atomic halfway (D13).
func (s *Service) Record(ctx context.Context, req RecordRequest) (Recorded, error) {
	release, err := s.acquire(ctx, "record")
	if err != nil {
		return Recorded{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return Recorded{}, redact("record", "status", err)
	}
	if err := checkView(req.View, st); err != nil {
		return Recorded{}, err
	}

	paths := dedupe(req.Paths)
	if len(paths) == 0 {
		return Recorded{}, &Refusal{Reason: NothingSelected, Message: nothingSelectedMessage}
	}

	id, err := s.effectiveIdentity(ctx)
	if err != nil {
		return Recorded{}, redact("record", "identity", err)
	}
	if id == nil {
		return Recorded{}, &Refusal{Reason: NoIdentity, Message: noIdentityMessage}
	}

	if err := s.recordable(st, paths); err != nil {
		return Recorded{}, err
	}

	// Expected fences the record on the Status read above, under the same
	// semaphore (sidecar design SD15): a view moved outside the editor since
	// then fails as Stale instead of recording onto the wrong view.
	change, err := s.record(repo.RecordRequest{Identity: id.Name, Message: req.Message, Paths: strs(paths), Expected: st.State})
	if err != nil {
		return Recorded{}, recordError(err, id.Name)
	}
	return Recorded{Hash: change.Hash, Message: req.Message, View: st.View, Identity: *id, Paths: paths}, nil
}

// record runs Repo.Record under context.WithTimeout(Lifetime, CLITimeout).
func (s *Service) record(req repo.RecordRequest) (repo.Change, error) {
	ctx, cancel := context.WithTimeout(s.cfg.Lifetime, s.cfg.CLITimeout)
	defer cancel()
	return s.cfg.Repo.Record(ctx, req)
}

// recordError turns Repo.Record's error into what Record returns. name is
// the effective identity's name, for the IdentityMissing message.
func recordError(err error, name string) error {
	var re *repo.Error
	if errors.As(err, &re) {
		switch re.Kind {
		case repo.NothingToRecord:
			return &Refusal{Reason: NothingToRecord, Message: nothingToRecordMessage, Atomic: re}
		case repo.ConflictMarkers:
			return &Refusal{Reason: ConflictMarkers, Message: conflictMarkersMessage, Atomic: re}
		case repo.IdentityMissing:
			return &Refusal{Reason: NoIdentity, Message: "the identity " + name + " doesn't exist on this machine", Atomic: re}
		}
	}
	return redact("record", "atomic", repoError("record", err))
}

// dedupe returns paths with every repeat after the first removed, in order.
func dedupe(paths []workspace.Path) []workspace.Path {
	out := make([]workspace.Path, 0, len(paths))
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// strs returns each path's String, in order.
func strs(paths []workspace.Path) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, p.String())
	}
	return out
}

// recordable checks every path in paths against st and the files on disk,
// and returns nil when all of them may be recorded. Otherwise it returns a
// *Refusal for the worst problem any path has (NotRecordable, then
// EmptyFile, then ConflictMarkers), listing each path with that problem in
// order, or a failure when a file can't be checked.
func (s *Service) recordable(st repo.Status, paths []workspace.Path) error {
	worst := Reason(0)
	byReason := map[Reason][]Blocker{}
	for _, p := range paths {
		reason, b, err := s.checkPath(st, p)
		if err != nil {
			return err
		}
		if reason == 0 {
			continue
		}
		byReason[reason] = append(byReason[reason], b)
		if worst == 0 || rank(reason) < rank(worst) {
			worst = reason
		}
	}
	switch worst {
	case 0:
		return nil
	case NotRecordable:
		return &Refusal{Reason: NotRecordable, Message: notRecordableMessage, Entries: byReason[worst]}
	case EmptyFile:
		return &Refusal{Reason: EmptyFile, Message: emptyFileMessage, Entries: byReason[worst]}
	default:
		return &Refusal{Reason: ConflictMarkers, Message: conflictMarkersMessage, Entries: byReason[worst]}
	}
}

// rank orders the problems a selected path can have, the worst first.
func rank(r Reason) int {
	switch r {
	case NotRecordable:
		return 0
	case EmptyFile:
		return 1
	}
	return 2
}

// checkPath returns p's first problem, in §5.3's order, as a reason and its
// blocker, or a zero reason when p may be recorded. A Stat or Read error
// that says nothing about the file is a failure.
func (s *Service) checkPath(st repo.Status, p workspace.Path) (Reason, Blocker, error) {
	b := Blocker{Path: p.String()}
	e, ok := entryFor(st, p)
	if !ok {
		b.Advice = adviceNothingUnrecorded
		return NotRecordable, b, nil
	}
	b.Code = e.Code
	if stateOf(e.Status) != FileUnrecorded {
		c, err := s.classify(e)
		if err != nil {
			return 0, Blocker{}, redact("record", "stat", err)
		}
		b.Advice = c.Advice
		if b.Advice == "" {
			// A "clean" entry: the classifier has nothing to say about it,
			// and it has nothing to record.
			b.Advice = adviceNothingUnrecorded
		}
		return NotRecordable, b, nil
	}

	info, err := s.cfg.Files.Stat(p)
	switch {
	case errors.Is(err, workspace.ErrNotRegular), errors.Is(err, fs.ErrNotExist):
		b.Advice = adviceNotRegular
		return NotRecordable, b, nil
	case err != nil:
		return 0, Blocker{}, redact("record", "stat", err)
	case !info.Mode().IsRegular():
		b.Advice = adviceNotRegular
		return NotRecordable, b, nil
	case info.Size() == 0:
		b.Advice = adviceEmpty
		return EmptyFile, b, nil
	}

	doc, err := s.cfg.Files.Read(p)
	switch {
	case errors.Is(err, workspace.ErrNotRegular), errors.Is(err, fs.ErrNotExist),
		errors.Is(err, workspace.ErrNotText), errors.Is(err, workspace.ErrTooLarge):
		b.Advice = adviceNotRegularText
		return NotRecordable, b, nil
	case err != nil:
		return 0, Blocker{}, redact("record", "read", err)
	case doc.Size == 0:
		// Emptied between the Stat and the Read: still D9's hazard.
		b.Advice = adviceEmpty
		return EmptyFile, b, nil
	}
	for line := range strings.SplitSeq(doc.Text, "\n") {
		if strings.HasPrefix(line, conflictMarker) {
			b.Advice = adviceConflicted
			return ConflictMarkers, b, nil
		}
	}
	return 0, Blocker{}, nil
}
