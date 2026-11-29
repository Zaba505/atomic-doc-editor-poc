package editor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// ChangesView is the changes panel: every unrecorded entry, which of them can
// be recorded here, and what to do with the rest.
type ChangesView struct {
	View         string         // status.View
	Entries      []ChangeEntry  // one per status entry, in status order
	AddedWarning bool           // some entry is "added": unselected added files will be un-staged
	Identity     *repo.Identity // nil: record is disabled (D7)
}

// ChangeEntry is one status entry in a [ChangesView].
type ChangeEntry struct {
	Path       string // as atomic reports it
	Code       string
	State      FileState
	Recordable bool
	Advice     string
}

// The advice the classifier gives each entry (§5.3).
const (
	adviceRecord     = "record it first"
	adviceEmpty      = "add at least one line, then record"
	adviceHidden     = "managed by Atomic: record or restore it with the CLI"
	adviceBadPath    = "the editor can't open this path: record or restore it with the CLI"
	adviceUntracked  = "move it out of the working copy, or add it to .atomicignore"
	adviceConflicted = "resolve the markers and record"
	adviceCLI        = "record or restore it with the CLI"
	adviceNotRegular = "not a regular file: record or restore it with the CLI"
)

// classify decides whether e can be recorded here and, either way, what the
// user should do with it (§5.3). It applies, in order: the path, which must
// pass workspace.ParsePath; the state, which must be FileUnrecorded; and the
// file, which must be a regular file of at least one byte. Only the last rule
// calls Files.Stat, at most once. A Stat failure other than a missing or
// non-regular file is an error.
func (s *Service) classify(e repo.StatusEntry) (ChangeEntry, error) {
	c := ChangeEntry{Path: e.Path, Code: e.Code, State: stateOf(e.Status)}

	p, err := workspace.ParsePath(e.Path)
	switch {
	case errors.Is(err, workspace.ErrHidden):
		c.Advice = adviceHidden
		return c, nil
	case err != nil:
		c.Advice = adviceBadPath
		return c, nil
	}

	switch c.State {
	case FileUntracked:
		c.Advice = adviceUntracked
		return c, nil
	case FileConflicted:
		c.Advice = adviceConflicted
		return c, nil
	case FileDeleted, FileOther:
		c.Advice = adviceCLI
		return c, nil
	case FileRecorded:
		// A "clean" entry: there is nothing here to record or to do.
		return c, nil
	case FileUnrecorded:
	default:
		// A state §5.3 doesn't name: the CLI is the way out.
		c.Advice = adviceCLI
		return c, nil
	}

	info, err := s.cfg.Files.Stat(p)
	switch {
	case errors.Is(err, workspace.ErrNotRegular), errors.Is(err, fs.ErrNotExist):
		c.Advice = adviceNotRegular
		return c, nil
	case err != nil:
		return ChangeEntry{}, fmt.Errorf("editor: stat: %w", err)
	case !info.Mode().IsRegular():
		c.Advice = adviceNotRegular
		return c, nil
	case info.Size() == 0:
		c.Advice = adviceEmpty
		return c, nil
	}
	c.Recordable = true
	c.Advice = adviceRecord
	return c, nil
}

// Changes returns the changes panel: one entry per status entry, each
// classified, and the effective identity that would sign a record. It only
// reads.
func (s *Service) Changes(ctx context.Context) (ChangesView, error) {
	release, err := s.acquire(ctx, "changes")
	if err != nil {
		return ChangesView{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return ChangesView{}, err
	}
	id, err := s.effectiveIdentity(ctx)
	if err != nil {
		return ChangesView{}, err
	}

	v := ChangesView{View: st.View, Identity: id, Entries: make([]ChangeEntry, 0, len(st.Entries))}
	for _, e := range st.Entries {
		c, err := s.classify(e)
		if err != nil {
			return ChangesView{}, err
		}
		v.Entries = append(v.Entries, c)
		if e.Status == "added" {
			v.AddedWarning = true
		}
	}
	return v, nil
}
