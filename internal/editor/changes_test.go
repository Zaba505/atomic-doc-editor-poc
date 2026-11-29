package editor_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The classifier's advice texts, written out once.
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

func TestChanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		desc       string
		entry      repo.StatusEntry
		stat       *statResult // nil: no stat answer, so Stat gives fs.ErrNotExist
		state      editor.FileState
		recordable bool
		advice     string
		statCalled bool
	}{
		{"modified", entry("docs/a.md", "modified", "M"), ptr(regular(10)), editor.FileUnrecorded, true, adviceRecord, true},
		{"added", entry("docs/b.md", "added", "A"), ptr(regular(1)), editor.FileUnrecorded, true, adviceRecord, true},
		{"permissions changed", entry("docs/p.sh", "permissions_changed", "P"), ptr(regular(4)), editor.FileUnrecorded, true, adviceRecord, true},
		{"type changed to a symlink", entry("docs/t.md", "type_changed", "T"), &statResult{err: fmt.Errorf("%w: the last element is a symlink", workspace.ErrNotRegular)}, editor.FileUnrecorded, false, adviceNotRegular, true},
		{"modified but gone", entry("docs/gone.md", "modified", "M"), nil, editor.FileUnrecorded, false, adviceNotRegular, true},
		{"modified, a directory with no error", entry("docs/dir", "modified", "M"), &statResult{info: fileInfo{mode: fs.ModeDir | 0o755}}, editor.FileUnrecorded, false, adviceNotRegular, true},
		{"zero bytes", entry("docs/empty.md", "modified", "M"), ptr(regular(0)), editor.FileUnrecorded, false, adviceEmpty, true},
		{"the root vault", entry(".vault/x.md", "modified", "M"), ptr(regular(5)), editor.FileUnrecorded, false, adviceHidden, false},
		{"atomic's config", entry(".atomic/config.toml", "modified", "M"), ptr(regular(5)), editor.FileUnrecorded, false, adviceHidden, false},
		{"an invalid path", entry("-x.txt", "modified", "M"), ptr(regular(5)), editor.FileUnrecorded, false, adviceBadPath, false},
		{"untracked", entry("notes.txt", "untracked", "?"), ptr(regular(5)), editor.FileUntracked, false, adviceUntracked, false},
		{"conflicted", entry("docs/c.md", "conflicted", "C"), ptr(regular(5)), editor.FileConflicted, false, adviceConflicted, false},
		{"deleted", entry("docs/d.md", "deleted", "D"), nil, editor.FileDeleted, false, adviceCLI, false},
		{"pending untrack", entry("docs/u.md", "pending_untrack", "U"), ptr(regular(5)), editor.FileOther, false, adviceCLI, false},
		{"a status §5.3 doesn't name", entry("docs/n.md", "renamed", "R"), ptr(regular(5)), editor.FileOther, false, adviceCLI, false},
		{"clean", entry("docs/k.md", "clean", ""), ptr(regular(5)), editor.FileRecorded, false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{statuses: []statusResult{{st: status("dev", tc.entry)}}}
			f := &fakeFiles{stats: map[string]statResult{}}
			if tc.stat != nil {
				f.stats[tc.entry.Path] = *tc.stat
			}
			s := newService(t, config(r, f))

			v, err := s.Changes(context.Background())

			require.NoError(t, err)
			require.Equal(t, "dev", v.View)
			require.Equal(t, []editor.ChangeEntry{{
				Path:       tc.entry.Path,
				Code:       tc.entry.Code,
				State:      tc.state,
				Recordable: tc.recordable,
				Advice:     tc.advice,
			}}, v.Entries)
			require.Equal(t, tc.entry.Status == "added", v.AddedWarning)
			if tc.statCalled {
				require.Equal(t, []call{{Op: "Stat", Arg: tc.entry.Path}}, f.Calls())
			} else {
				require.Empty(t, f.Calls(), "Stat isn't called")
			}
		})
	}
}

func TestChangesMany(t *testing.T) {
	t.Parallel()
	entries := []repo.StatusEntry{
		entry(".atomic/config.toml", "modified", "M"),
		entry(".vault/x.md", "modified", "M"),
		entry("docs/a.md", "modified", "M"),
		entry("docs/b.md", "added", "A"),
		entry("docs/c.md", "conflicted", "C"),
		entry("docs/d.md", "deleted", "D"),
		entry("docs/empty.md", "modified", "M"),
		entry("notes.txt", "untracked", "?"),
	}
	r := &fakeRepo{statuses: []statusResult{{st: status("dev", entries...)}}}
	f := &fakeFiles{stats: map[string]statResult{
		"docs/a.md":     regular(3),
		"docs/b.md":     regular(3),
		"docs/empty.md": regular(0),
	}}
	s := newService(t, config(r, f))

	v, err := s.Changes(context.Background())

	require.NoError(t, err)
	require.True(t, v.AddedWarning)
	var paths, advice []string
	var recordable []string
	for _, e := range v.Entries {
		paths = append(paths, e.Path)
		advice = append(advice, e.Advice)
		if e.Recordable {
			recordable = append(recordable, e.Path)
		}
	}
	require.Equal(t, []string{".atomic/config.toml", ".vault/x.md", "docs/a.md", "docs/b.md", "docs/c.md", "docs/d.md", "docs/empty.md", "notes.txt"}, paths, "status order")
	require.Equal(t, []string{adviceHidden, adviceHidden, adviceRecord, adviceRecord, adviceConflicted, adviceCLI, adviceEmpty, adviceUntracked}, advice)
	require.Equal(t, []string{"docs/a.md", "docs/b.md"}, recordable)
	require.Equal(t, []string{"Stat", "Stat", "Stat"}, f.Ops(), "Stat runs once per unrecorded entry with a valid path, and nothing else is called")
}

func TestChangesNoEntries(t *testing.T) {
	t.Parallel()
	r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}}
	f := &fakeFiles{}

	v, err := newService(t, config(r, f)).Changes(context.Background())

	require.NoError(t, err)
	require.Empty(t, v.Entries)
	require.False(t, v.AddedWarning)
	require.Empty(t, f.Ops())
}

func TestChangesStatFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("docs/a.md", "modified", "M"))}}}
	f := &fakeFiles{stats: map[string]statResult{"docs/a.md": {err: boom}}}

	_, err := newService(t, config(r, f)).Changes(context.Background())

	require.ErrorIs(t, err, boom)
	var ref *editor.Refusal
	require.False(t, errors.As(err, &ref))
}

func TestChangesStatusLocked(t *testing.T) {
	t.Parallel()
	atomicErr := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}
	r := &fakeRepo{statuses: []statusResult{{err: atomicErr}}}
	f := &fakeFiles{}

	_, err := newService(t, config(r, f)).Changes(context.Background())

	ref := asRefusal(t, err)
	require.Equal(t, editor.Locked, ref.Reason)
	require.Empty(t, f.Ops())
}

func TestChangesContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}}
		c := config(r, &fakeFiles{})
		c.Identity = "alice"
		s := newService(t, c)

		_, err := s.Changes(t.Context())
		require.NoError(t, err)

		require.Equal(t, []string{"Status", "IdentityByName"}, r.Ops())
		for _, call := range r.Calls() {
			require.True(t, call.HasDeadline, call.Op)
			require.Equal(t, start.Add(c.CLITimeout), call.Deadline, call.Op)
			require.NoError(t, call.Err, call.Op)
		}
	})
}
