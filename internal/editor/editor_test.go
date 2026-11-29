package editor_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// The banners and messages the tests compare against, written out once.
const (
	conflictBanner  = "conflicted: lines between >>>>>>> N and <<<<<<< N are the alternatives; ======= N [HASH] separates them"
	untrackedBanner = "not tracked: read-only"
	notTextReason   = "binary or not UTF-8; not editable"
	tooLargeReason  = "too large to edit here"
	lockedMessage   = "another atomic command is using this working copy (a terminal or an agent hook?)"
)

// fixedNow is the tests' clock.
func fixedNow() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }

func mustPath(t *testing.T, s string) workspace.Path {
	t.Helper()
	p, err := workspace.ParsePath(s)
	require.NoError(t, err)
	return p
}

// document decodes raw as the file at p.
func document(t *testing.T, p workspace.Path, raw string) workspace.Document {
	t.Helper()
	d, err := workspace.Decode([]byte(raw))
	require.NoError(t, err)
	d.Path = p
	return d
}

func status(view string, entries ...repo.StatusEntry) repo.Status {
	return repo.Status{SchemaVersion: 1, View: view, Clean: len(entries) == 0, Entries: entries}
}

func entry(path, st, code string) repo.StatusEntry {
	return repo.StatusEntry{Path: path, Status: st, Code: code}
}

// config is a valid Config over r and f.
func config(r editor.Repo, f editor.Files) editor.Config {
	return editor.Config{
		Repo:           r,
		Files:          f,
		Now:            fixedNow,
		Lifetime:       context.Background(),
		LockWait:       5 * time.Second,
		CLITimeout:     60 * time.Second,
		PushTimeout:    5 * time.Minute,
		RequestTimeout: 60 * time.Second,
	}
}

func newService(t *testing.T, c editor.Config) *editor.Service {
	t.Helper()
	s, err := editor.New(c)
	require.NoError(t, err)
	return s
}

// asRefusal returns err's *editor.Refusal, failing the test without one.
func asRefusal(t *testing.T, err error) *editor.Refusal {
	t.Helper()
	var ref *editor.Refusal
	require.ErrorAs(t, err, &ref)
	return ref
}

func TestNew(t *testing.T) {
	t.Parallel()

	t.Run("every missing field is named in one error", func(t *testing.T) {
		t.Parallel()
		_, err := editor.New(editor.Config{LockWait: -time.Second})
		require.Error(t, err)
		for _, name := range []string{"Repo", "Files", "Now", "Lifetime", "LockWait", "CLITimeout", "PushTimeout", "RequestTimeout"} {
			require.Contains(t, err.Error(), name)
		}
	})

	t.Run("each duration must be positive", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"LockWait", "CLITimeout", "PushTimeout", "RequestTimeout"} {
			c := config(&fakeRepo{}, &fakeFiles{})
			switch name {
			case "LockWait":
				c.LockWait = 0
			case "CLITimeout":
				c.CLITimeout = 0
			case "PushTimeout":
				c.PushTimeout = -time.Minute
			case "RequestTimeout":
				c.RequestTimeout = 0
			}
			_, err := editor.New(c)
			require.Error(t, err, name)
			require.Contains(t, err.Error(), name)
		}
	})

	t.Run("Identity and Cloned may be empty, and New makes no call", func(t *testing.T) {
		t.Parallel()
		r, f := &fakeRepo{}, &fakeFiles{}
		c := config(r, f)
		c.Identity, c.Cloned = "", nil
		s, err := editor.New(c)
		require.NoError(t, err)
		require.NotNil(t, s)
		require.Empty(t, r.Calls())
		require.Empty(t, f.Ops())
	})
}

func TestReason(t *testing.T) {
	t.Parallel()
	all := []editor.Reason{
		editor.Busy, editor.ViewChanged, editor.Stale, editor.Dirty, editor.NotEditable,
		editor.NotRecordable, editor.NothingSelected, editor.EmptyFile, editor.ConflictMarkers,
		editor.NothingToRecord, editor.NoIdentity, editor.InvalidViewName, editor.ViewExists,
		editor.ViewNotFound, editor.Diverged, editor.RemoteRejected, editor.Auth,
		editor.RemoteNotFound, editor.Offline, editor.Locked, editor.PushFailed,
	}
	require.Len(t, all, 21)
	seen := map[string]bool{}
	for i, r := range all {
		if i > 0 {
			require.Equal(t, all[i-1]+1, r, "%s is out of order", r)
		}
		s := r.String()
		require.NotEmpty(t, s)
		require.False(t, seen[s], "%q is not unique", s)
		seen[s] = true
	}
	require.NotEqual(t, editor.Reason(0), editor.Busy)
}

func TestFileStateString(t *testing.T) {
	t.Parallel()
	require.Equal(t, "recorded", editor.FileRecorded.String())
	require.Equal(t, "unrecorded", editor.FileUnrecorded.String())
	require.Equal(t, "conflicted", editor.FileConflicted.String())
	require.Equal(t, "untracked", editor.FileUntracked.String())
	require.Equal(t, "deleted", editor.FileDeleted.String())
	require.Equal(t, "other", editor.FileOther.String())
}

func TestRefusalError(t *testing.T) {
	t.Parallel()
	p := mustPath(t, "docs/secret.md")
	cur := editor.OpenFile{Doc: document(t, p, "secret text\n")}
	ref := &editor.Refusal{
		Reason:  editor.Stale,
		Message: p.String() + " changed on disk since you opened it",
		Entries: []editor.Blocker{{Path: p.String(), Code: "M", Advice: "record it first"}},
		Atomic:  &repo.Error{Op: "status", Kind: repo.Internal, Message: "secret atomic text"},
		Current: &cur,
	}
	var err error = ref
	require.Equal(t, "editor: "+editor.Stale.String(), err.Error())
	require.NotContains(t, err.Error(), "docs/secret.md")
	require.NotContains(t, err.Error(), "secret")
	require.NotContains(t, err.Error(), ref.Message)
	require.Nil(t, errors.Unwrap(err))
}

func TestOpen(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"

	type want struct {
		state    editor.FileState
		code     string
		editable bool
		banners  []string
		text     string
		readOnly string
	}
	cases := []struct {
		desc    string
		entries []repo.StatusEntry
		tracked bool
		raw     string // the file's bytes; read is used instead when set
		read    error
		want    want
		wantErr error
	}{
		{
			desc: "no entry and tracked: recorded, editable", tracked: true, raw: "hello\n",
			want: want{state: editor.FileRecorded, editable: true, text: "hello\n"},
		},
		{
			desc: "clean entry: recorded, editable", entries: []repo.StatusEntry{entry(name, "clean", "")}, raw: "hello\n",
			want: want{state: editor.FileRecorded, editable: true, text: "hello\n"},
		},
		{
			desc: "M: unrecorded, editable", entries: []repo.StatusEntry{entry(name, "modified", "M")}, raw: "hello\n",
			want: want{state: editor.FileUnrecorded, code: "M", editable: true, text: "hello\n"},
		},
		{
			desc: "A: unrecorded, editable", entries: []repo.StatusEntry{entry(name, "added", "A")}, raw: "hello\n",
			want: want{state: editor.FileUnrecorded, code: "A", editable: true, text: "hello\n"},
		},
		{
			desc: "T: unrecorded, editable", entries: []repo.StatusEntry{entry(name, "type_changed", "T")}, raw: "hello\n",
			want: want{state: editor.FileUnrecorded, code: "T", editable: true, text: "hello\n"},
		},
		{
			desc: "P: unrecorded, editable", entries: []repo.StatusEntry{entry(name, "permissions_changed", "P")}, raw: "hello\n",
			want: want{state: editor.FileUnrecorded, code: "P", editable: true, text: "hello\n"},
		},
		{
			desc: "C: conflicted, editable, with the conflict banner", entries: []repo.StatusEntry{entry(name, "conflicted", "C")}, raw: "a\n",
			want: want{state: editor.FileConflicted, code: "C", editable: true, banners: []string{conflictBanner}, text: "a\n"},
		},
		{
			desc: "?: untracked, read-only", entries: []repo.StatusEntry{entry(name, "untracked", "?")}, raw: "x\n",
			want: want{state: editor.FileUntracked, code: "?", banners: []string{untrackedBanner}, text: "x\n"},
		},
		{
			desc: "no entry and not tracked: untracked (ignored), read-only", tracked: false, raw: "x\n",
			want: want{state: editor.FileUntracked, banners: []string{untrackedBanner}, text: "x\n"},
		},
		{
			desc: "pending_untrack: other, read-only", entries: []repo.StatusEntry{entry(name, "pending_untrack", "U")}, raw: "x\n",
			want: want{state: editor.FileOther, code: "U", banners: []string{"atomic reports this file as pending_untrack: use the CLI"}, text: "x\n"},
		},
		{
			desc: "a status atomic may add later: other, read-only", entries: []repo.StatusEntry{entry(name, "renamed", "R")}, raw: "x\n",
			want: want{state: editor.FileOther, code: "R", banners: []string{"atomic reports this file as renamed: use the CLI"}, text: "x\n"},
		},
		{
			desc: "mixed line endings: read-only, with its banner", tracked: true, raw: "a\r\nb\n",
			want: want{state: editor.FileRecorded, banners: []string{"read-only: mixed line endings"}, text: "a\nb\n", readOnly: "mixed line endings"},
		},
		{
			desc: "ErrNotText: read-only, no text", tracked: true, read: workspace.ErrNotText,
			want: want{state: editor.FileRecorded, banners: []string{"read-only: " + notTextReason}, readOnly: notTextReason},
		},
		{
			desc: "ErrTooLarge: read-only, no text", entries: []repo.StatusEntry{entry(name, "modified", "M")}, read: fmt.Errorf("%w: larger than 10 bytes", workspace.ErrTooLarge),
			want: want{state: editor.FileUnrecorded, code: "M", banners: []string{"read-only: " + tooLargeReason}, readOnly: tooLargeReason},
		},
		{
			desc: "ErrNotRegular is returned", tracked: true, read: workspace.ErrNotRegular, wantErr: workspace.ErrNotRegular,
		},
		{
			desc: "fs.ErrNotExist is returned", tracked: true, read: fs.ErrNotExist, wantErr: fs.ErrNotExist,
		},
		{
			desc: "D: deleted, and the missing file is returned", entries: []repo.StatusEntry{entry(name, "deleted", "D")}, read: fs.ErrNotExist, wantErr: fs.ErrNotExist,
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			p := mustPath(t, name)
			r := &fakeRepo{
				statuses: []statusResult{{st: status("dev", tc.entries...)}},
				tracked:  map[string]bool{name: tc.tracked},
			}
			res := readResult{err: tc.read}
			if tc.read == nil {
				res.doc = document(t, p, tc.raw)
			}
			f := &fakeFiles{reads: map[string]readResult{name: res}}
			s := newService(t, config(r, f))

			got, err := s.Open(t.Context(), p)

			wantOps := []string{"Status"}
			if len(tc.entries) == 0 {
				wantOps = append(wantOps, "Tracked")
			}
			require.Equal(t, wantOps, r.Ops(), "Tracked is called exactly when the file has no entry")
			require.Equal(t, []string{"Read"}, f.Ops())

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				var ref *editor.Refusal
				require.False(t, errors.As(err, &ref))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want.state, got.State)
			require.Equal(t, tc.want.code, got.Code)
			require.Equal(t, tc.want.editable, got.Editable)
			require.Equal(t, tc.want.banners, got.Banners)
			require.Equal(t, tc.want.text, got.Doc.Text)
			require.Equal(t, tc.want.readOnly, got.Doc.ReadOnly)
			require.Equal(t, p, got.Doc.Path)
			require.Equal(t, "dev", got.View)
		})
	}
}

func TestTree(t *testing.T) {
	t.Parallel()
	paths := []string{"z.md", "docs", "docs/a.md", "docs/b.md", "c.md", "d.md", "e.md", "f.md", "g.md", "h.md", "i.md"}
	listing := workspace.Listing{Truncated: true}
	for _, s := range paths {
		listing.Entries = append(listing.Entries, workspace.Entry{Path: mustPath(t, s), Dir: s == "docs"})
	}
	r := &fakeRepo{statuses: []statusResult{{st: status("dev",
		entry("c.md", "added", "A"),
		entry("d.md", "untracked", "?"),
		entry("docs/a.md", "modified", "M"),
		entry("e.md", "conflicted", "C"),
		entry("f.md", "type_changed", "T"),
		entry("g.md", "permissions_changed", "P"),
		entry("h.md", "deleted", "D"),
		entry("i.md", "pending_untrack", "U"),
	)}}}
	f := &fakeFiles{listing: listing}
	s := newService(t, config(r, f))

	got, err := s.Tree(t.Context())
	require.NoError(t, err)
	require.True(t, got.Truncated)
	var gotPaths, badges []string
	for _, e := range got.Entries {
		gotPaths = append(gotPaths, e.Path.String())
		badges = append(badges, e.Badge)
		require.Equal(t, e.Path.String() == "docs", e.Dir)
	}
	require.Equal(t, paths, gotPaths, "entries keep List's order")
	require.Equal(t, []string{"", "", "M", "", "A", "?", "C", "T", "P", "", ""}, badges)
	require.Equal(t, []string{"Status"}, r.Ops())
	require.Equal(t, []string{"List"}, f.Ops())
}

func TestSave(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	const base = "the-form-base"

	type wantFile struct {
		state    editor.FileState
		code     string
		editable bool
		banners  []string
	}
	cases := []struct {
		desc     string
		view     string
		before   []repo.StatusEntry
		after    *statusResult // the second Status; the first is repeated when nil
		tracked  bool
		writeErr error
		want     *wantFile
		reason   editor.Reason
		message  string
		wantErr  error
		noWrite  bool
	}{
		{
			desc: "a recorded file comes back M and unrecorded", tracked: true,
			after: &statusResult{st: status("dev", entry(name, "modified", "M"))},
			want:  &wantFile{state: editor.FileUnrecorded, code: "M", editable: true},
		},
		{
			desc: "an M file stays unrecorded", before: []repo.StatusEntry{entry(name, "modified", "M")},
			want: &wantFile{state: editor.FileUnrecorded, code: "M", editable: true},
		},
		{
			desc: "a C file saved without markers becomes M", before: []repo.StatusEntry{entry(name, "conflicted", "C")},
			after: &statusResult{st: status("dev", entry(name, "modified", "M"))},
			want:  &wantFile{state: editor.FileUnrecorded, code: "M", editable: true},
		},
		{
			desc: "an untracked file is not editable", before: []repo.StatusEntry{entry(name, "untracked", "?")},
			reason: editor.NotEditable, message: "untracked: not editable here", noWrite: true,
		},
		{
			desc: "an ignored file is not editable", tracked: false,
			reason: editor.NotEditable, message: "untracked: not editable here", noWrite: true,
		},
		{
			desc: "a deleted file is not editable", before: []repo.StatusEntry{entry(name, "deleted", "D")},
			reason: editor.NotEditable, message: "deleted: not editable here", noWrite: true,
		},
		{
			desc: "a pending_untrack file is not editable", before: []repo.StatusEntry{entry(name, "pending_untrack", "U")},
			reason: editor.NotEditable, message: "other: not editable here", noWrite: true,
		},
		{
			desc: "the view changed", view: "dev", tracked: true,
			reason: editor.ViewChanged, message: "the current view changed outside the editor (now feature); reload", noWrite: true,
		},
		{
			desc: "ErrTooLarge", tracked: true, writeErr: fmt.Errorf("%w: larger than 10 bytes", workspace.ErrTooLarge),
			reason: editor.NotEditable, message: tooLargeReason,
		},
		{
			desc: "ErrNotText", tracked: true, writeErr: workspace.ErrNotText,
			reason: editor.NotEditable, message: notTextReason,
		},
		{
			desc: "ErrReadOnly", tracked: true, writeErr: fmt.Errorf("%w: mixed line endings", workspace.ErrReadOnly),
			reason: editor.NotEditable, message: "mixed line endings; read-only",
		},
		{
			desc: "ErrNotRegular is returned", tracked: true, writeErr: workspace.ErrNotRegular, wantErr: workspace.ErrNotRegular,
		},
		{
			desc: "fs.ErrNotExist is returned", tracked: true, writeErr: fs.ErrNotExist, wantErr: fs.ErrNotExist,
		},
		{
			desc: "a failing second Status still saves", tracked: true,
			after: &statusResult{err: &repo.Error{Op: "status", Kind: repo.Internal, Exit: 128}},
			want:  &wantFile{state: editor.FileUnrecorded, editable: true},
		},
		{
			desc: "a failing second Status keeps a conflicted file's state", before: []repo.StatusEntry{entry(name, "conflicted", "C")},
			after: &statusResult{err: &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3}},
			want:  &wantFile{state: editor.FileConflicted, code: "C", editable: true, banners: []string{conflictBanner}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			p := mustPath(t, name)
			view := tc.view
			first := status("dev", tc.before...)
			if view != "" {
				first.View = "feature"
			} else {
				view = "dev"
			}
			r := &fakeRepo{
				statuses: []statusResult{{st: first}},
				tracked:  map[string]bool{name: tc.tracked},
			}
			if tc.after != nil {
				r.statuses = append(r.statuses, *tc.after)
			}
			written := document(t, p, "new text\n")
			var gotBase, gotText string
			f := &fakeFiles{write: func(_ workspace.Path, b, text string) (workspace.Document, error) {
				gotBase, gotText = b, text
				if tc.writeErr != nil {
					return workspace.Document{}, tc.writeErr
				}
				return written, nil
			}}
			s := newService(t, config(r, f))

			got, err := s.Save(t.Context(), editor.SaveRequest{Path: p, View: view, Base: base, Text: "new text\n"})

			if tc.noWrite {
				require.NotContains(t, f.Ops(), "Write")
			} else {
				require.Equal(t, []string{"Write"}, f.Ops())
				require.Equal(t, base, gotBase)
				require.Equal(t, "new text\n", gotText)
			}
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
				var ref *editor.Refusal
				require.False(t, errors.As(err, &ref))
			case tc.reason != 0:
				ref := asRefusal(t, err)
				require.Equal(t, tc.reason, ref.Reason)
				require.Equal(t, tc.message, ref.Message)
				require.Nil(t, ref.Current)
			default:
				require.NoError(t, err)
				require.Equal(t, written, got.Doc)
				require.Equal(t, tc.want.state, got.State)
				require.Equal(t, tc.want.code, got.Code)
				require.Equal(t, tc.want.editable, got.Editable)
				require.Equal(t, tc.want.banners, got.Banners)
				require.Equal(t, "dev", got.View)
			}
		})
	}
}

func TestSaveStale(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	p := mustPath(t, name)
	disk := document(t, p, "someone else's text\n")
	r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}}
	f := &fakeFiles{
		reads: map[string]readResult{name: {doc: disk}},
		write: func(workspace.Path, string, string) (workspace.Document, error) {
			return workspace.Document{}, workspace.ErrStale
		},
	}
	s := newService(t, config(r, f))

	_, err := s.Save(t.Context(), editor.SaveRequest{Path: p, View: "dev", Base: "old", Text: "mine\n"})

	ref := asRefusal(t, err)
	require.Equal(t, editor.Stale, ref.Reason)
	require.Equal(t, "docs/guide.md changed on disk since you opened it", ref.Message)
	require.NotNil(t, ref.Current)
	require.Equal(t, "someone else's text\n", ref.Current.Doc.Text)
	require.Equal(t, disk.Base, ref.Current.Doc.Base)
	require.Equal(t, editor.FileUnrecorded, ref.Current.State)
	require.Equal(t, "M", ref.Current.Code)
	require.True(t, ref.Current.Editable)
	require.Equal(t, "dev", ref.Current.View)
	require.Equal(t, []string{"Write", "Read"}, f.Ops())
	require.Equal(t, []string{"Status", "Status"}, r.Ops())
}

func TestSaveStaleCurrentFails(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	p := mustPath(t, name)
	r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}}
	f := &fakeFiles{
		reads: map[string]readResult{name: {err: workspace.ErrNotRegular}},
		write: func(workspace.Path, string, string) (workspace.Document, error) {
			return workspace.Document{}, workspace.ErrStale
		},
	}
	s := newService(t, config(r, f))

	_, err := s.Save(t.Context(), editor.SaveRequest{Path: p, View: "dev", Base: "old", Text: "mine\n"})

	require.ErrorIs(t, err, workspace.ErrNotRegular)
	var ref *editor.Refusal
	require.False(t, errors.As(err, &ref))
}

// TestRepoErrors checks §3.8 for every method: a Locked *repo.Error becomes
// the Locked refusal, and any other error, such as a Timeout, is a failure
// that still wraps the *repo.Error.
func TestRepoErrors(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	methods := map[string]func(s *editor.Service, p workspace.Path) error{
		"Tree": func(s *editor.Service, _ workspace.Path) error {
			_, err := s.Tree(context.Background())
			return err
		},
		"Open": func(s *editor.Service, p workspace.Path) error {
			_, err := s.Open(context.Background(), p)
			return err
		},
		"Save": func(s *editor.Service, p workspace.Path) error {
			_, err := s.Save(context.Background(), editor.SaveRequest{Path: p, View: "dev"})
			return err
		},
	}
	for method, run := range methods {
		for _, from := range []string{"Status", "Tracked"} {
			if method == "Tree" && from == "Tracked" {
				continue
			}
			t.Run(method+" "+from+" Locked", func(t *testing.T) {
				t.Parallel()
				atomicErr := &repo.Error{Op: "status", Kind: repo.Locked, Exit: 3, Message: "Database already open"}
				r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}}
				if from == "Status" {
					r.statuses = []statusResult{{err: atomicErr}}
				} else {
					r.trackedErr = atomicErr
				}
				f := &fakeFiles{}
				s := newService(t, config(r, f))

				err := run(s, mustPath(t, name))

				ref := asRefusal(t, err)
				require.Equal(t, editor.Locked, ref.Reason)
				require.Equal(t, lockedMessage, ref.Message)
				require.Same(t, atomicErr, ref.Atomic)
				require.Empty(t, f.Ops())
			})
			t.Run(method+" "+from+" Timeout", func(t *testing.T) {
				t.Parallel()
				atomicErr := &repo.Error{Op: "status", Kind: repo.Timeout, Err: context.DeadlineExceeded}
				r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}}
				if from == "Status" {
					r.statuses = []statusResult{{err: atomicErr}}
				} else {
					r.trackedErr = atomicErr
				}
				f := &fakeFiles{}
				s := newService(t, config(r, f))

				err := run(s, mustPath(t, name))

				require.Error(t, err)
				var ref *editor.Refusal
				require.False(t, errors.As(err, &ref))
				var got *repo.Error
				require.ErrorAs(t, err, &got)
				require.Same(t, atomicErr, got)
				require.Empty(t, f.Ops())
			})
		}
	}
}
