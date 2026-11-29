package editor

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// FileState is D(F), a file on disk against its recorded version (§5.3).
// The File prefix keeps the constants clear of the Recorded and Pushed result
// types later stories add. The zero value is none of them.
type FileState int

// The values of D(F).
const (
	FileRecorded   FileState = iota + 1 // no status entry, or "clean", and tracked
	FileUnrecorded                      // M, A, T or P
	FileConflicted                      // C
	FileUntracked                       // ?, or no entry and not tracked (ignored)
	FileDeleted                         // D
	FileOther                           // pending_untrack, or a status §5.3 doesn't name
)

// String returns "recorded", "unrecorded", "conflicted", "untracked",
// "deleted" or "other", or "FileState(<n>)" for a value that is none of them.
func (f FileState) String() string {
	switch f {
	case FileRecorded:
		return "recorded"
	case FileUnrecorded:
		return "unrecorded"
	case FileConflicted:
		return "conflicted"
	case FileUntracked:
		return "untracked"
	case FileDeleted:
		return "deleted"
	case FileOther:
		return "other"
	}
	return "FileState(" + strconv.Itoa(int(f)) + ")"
}

// editable reports whether a file in state f may be edited, ignoring the
// document's own read-only reason.
func (f FileState) editable() bool {
	return f == FileRecorded || f == FileUnrecorded || f == FileConflicted
}

// entryFor returns p's entry in st, if it has one.
func entryFor(st repo.Status, p workspace.Path) (repo.StatusEntry, bool) {
	for _, e := range st.Entries {
		if e.Path == p.String() {
			return e, true
		}
	}
	return repo.StatusEntry{}, false
}

// stateOf maps a status entry's status to D(F).
func stateOf(status string) FileState {
	switch status {
	case "modified", "added", "type_changed", "permissions_changed":
		return FileUnrecorded
	case "conflicted":
		return FileConflicted
	case "untracked":
		return FileUntracked
	case "deleted":
		return FileDeleted
	case "clean":
		return FileRecorded
	}
	return FileOther
}

// fileState derives D(F) for p from st (§5.3). With no entry for p, it asks
// Repo.Tracked under context.WithTimeout(base, CLITimeout): a tracked file is
// recorded, and one that isn't is untracked (ignored). entry is p's entry,
// or the zero entry when it has none.
func (s *Service) fileState(base context.Context, st repo.Status, p workspace.Path) (state FileState, entry repo.StatusEntry, err error) {
	entry, ok := entryFor(st, p)
	if ok {
		return stateOf(entry.Status), entry, nil
	}
	tracked, err := s.tracked(base, p)
	if err != nil {
		return 0, repo.StatusEntry{}, err
	}
	if tracked {
		return FileRecorded, entry, nil
	}
	return FileUntracked, entry, nil
}

// TreeView is the file browser: the working copy's files with their status
// badges.
type TreeView struct {
	Entries   []TreeEntry
	Truncated bool
}

// TreeEntry is one file or directory in a [TreeView].
type TreeEntry struct {
	Path  workspace.Path
	Dir   bool
	Badge string // M, A, ?, C, T, P, or ""
}

// badge is a status's badge in the tree, or "".
func badge(status string) string {
	switch status {
	case "modified":
		return "M"
	case "added":
		return "A"
	case "untracked":
		return "?"
	case "conflicted":
		return "C"
	case "type_changed":
		return "T"
	case "permissions_changed":
		return "P"
	}
	return ""
}

// Tree returns the working copy's files in the order Files.List gives them,
// each with its status badge.
func (s *Service) Tree(ctx context.Context) (TreeView, error) {
	release, err := s.acquire(ctx, "tree")
	if err != nil {
		return TreeView{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return TreeView{}, err
	}
	listing, err := s.cfg.Files.List()
	if err != nil {
		return TreeView{}, fmt.Errorf("editor: list: %w", err)
	}

	badges := make(map[string]string, len(st.Entries))
	for _, e := range st.Entries {
		badges[e.Path] = badge(e.Status)
	}
	view := TreeView{Entries: make([]TreeEntry, 0, len(listing.Entries)), Truncated: listing.Truncated}
	for _, e := range listing.Entries {
		view.Entries = append(view.Entries, TreeEntry{Path: e.Path, Dir: e.Dir, Badge: badges[e.Path.String()]})
	}
	return view, nil
}

// OpenFile is one file as the editor pane shows it.
type OpenFile struct {
	Doc      workspace.Document // Text is "" when the file can't be shown
	State    FileState
	Code     string // F's status code; "" without an entry
	Editable bool
	Banners  []string
	View     string // status.View: the form's hidden view
}

// The read-only reasons of a document that can't be shown, and the messages
// of a save the file refuses.
const (
	notTextReason    = "binary or not UTF-8; not editable"
	tooLargeReason   = "too large to edit here"
	readOnlyMessage  = "mixed line endings; read-only"
	conflictedBanner = "conflicted: lines between >>>>>>> N and <<<<<<< N are the alternatives; ======= N [HASH] separates them"
	untrackedBanner  = "not tracked: read-only"
)

// openFile builds what the editor pane shows for doc in state, from p's
// status entry and the current view.
func openFile(doc workspace.Document, state FileState, entry repo.StatusEntry, view string) OpenFile {
	f := OpenFile{
		Doc:      doc,
		State:    state,
		Code:     entry.Code,
		Editable: state.editable() && doc.ReadOnly == "",
		View:     view,
	}
	if state == FileConflicted {
		f.Banners = append(f.Banners, conflictedBanner)
	}
	if doc.ReadOnly != "" {
		f.Banners = append(f.Banners, "read-only: "+doc.ReadOnly)
	}
	switch state {
	case FileUntracked:
		f.Banners = append(f.Banners, untrackedBanner)
	case FileOther:
		f.Banners = append(f.Banners, "atomic reports this file as "+entry.Status+": use the CLI")
	}
	return f
}

// Open returns p as the editor pane shows it. A file that isn't text, or is
// too large, opens read-only with no text. A path that isn't a regular file
// is an error matching workspace.ErrNotRegular, and a missing one matches
// fs.ErrNotExist.
func (s *Service) Open(ctx context.Context, p workspace.Path) (OpenFile, error) {
	release, err := s.acquire(ctx, "open")
	if err != nil {
		return OpenFile{}, err
	}
	defer release()
	return s.open(ctx, p)
}

// open is Open's work, run while the caller holds the semaphore. Every Repo
// call derives its context from base.
func (s *Service) open(base context.Context, p workspace.Path) (OpenFile, error) {
	st, err := s.status(base)
	if err != nil {
		return OpenFile{}, err
	}
	state, entry, err := s.fileState(base, st, p)
	if err != nil {
		return OpenFile{}, err
	}
	doc, err := s.cfg.Files.Read(p)
	switch {
	case errors.Is(err, workspace.ErrNotText):
		doc = workspace.Document{Path: p, ReadOnly: notTextReason}
	case errors.Is(err, workspace.ErrTooLarge):
		doc = workspace.Document{Path: p, ReadOnly: tooLargeReason}
	case err != nil:
		return OpenFile{}, fmt.Errorf("editor: read: %w", err)
	}
	return openFile(doc, state, entry, st.View), nil
}

// SaveRequest is one save of the editor's form.
type SaveRequest struct {
	Path             workspace.Path
	View, Base, Text string // the form's view and base, and the user's text
}

// Save writes req.Text to req.Path, following §5.4 (Edit and save), and
// returns the saved file. It writes only when req.View is still the current
// view, the file is editable, and the file on disk still hashes to req.Base.
//
// Once Save holds the semaphore, every Repo call runs under the service's
// lifetime, not ctx, so that closing the tab never interrupts a save (D13).
func (s *Service) Save(ctx context.Context, req SaveRequest) (OpenFile, error) {
	release, err := s.acquire(ctx, "save")
	if err != nil {
		return OpenFile{}, err
	}
	defer release()
	base := s.cfg.Lifetime

	st, err := s.status(base)
	if err != nil {
		return OpenFile{}, err
	}
	if err := checkView(req.View, st); err != nil {
		return OpenFile{}, err
	}
	state, entry, err := s.fileState(base, st, req.Path)
	if err != nil {
		return OpenFile{}, err
	}
	if !state.editable() {
		return OpenFile{}, &Refusal{Reason: NotEditable, Message: state.String() + ": not editable here"}
	}

	doc, err := s.cfg.Files.Write(req.Path, req.Base, req.Text)
	switch {
	case errors.Is(err, workspace.ErrStale):
		cur, err := s.open(base, req.Path)
		if err != nil {
			return OpenFile{}, err
		}
		return OpenFile{}, &Refusal{
			Reason:  Stale,
			Message: req.Path.String() + " changed on disk since you opened it",
			Current: &cur,
		}
	case errors.Is(err, workspace.ErrTooLarge):
		return OpenFile{}, &Refusal{Reason: NotEditable, Message: tooLargeReason}
	case errors.Is(err, workspace.ErrNotText):
		return OpenFile{}, &Refusal{Reason: NotEditable, Message: notTextReason}
	case errors.Is(err, workspace.ErrReadOnly):
		return OpenFile{}, &Refusal{Reason: NotEditable, Message: readOnlyMessage}
	case err != nil:
		return OpenFile{}, fmt.Errorf("editor: write: %w", err)
	}

	// The file is written: from here on a failure to read the new state is
	// not a failed save. The file keeps the state it had, except that a
	// recorded file has now been written over.
	saved := func() OpenFile {
		if state == FileRecorded {
			state = FileUnrecorded
		}
		return openFile(doc, state, entry, st.View)
	}
	after, err := s.status(base)
	if err != nil {
		return saved(), nil
	}
	newState, newEntry, err := s.fileState(base, after, req.Path)
	if err != nil {
		return saved(), nil
	}
	return openFile(doc, newState, newEntry, after.View), nil
}
