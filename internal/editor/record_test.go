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

// The messages and advice of Record's refusals, written out once.
const (
	nothingSelectedMessage = "select at least one file to record"
	noIdentityMessage      = "no Atomic identity; recording and pushing are disabled"
	notRecordableMessage   = "these files can't be recorded here:"
	emptyFileMessage       = "Atomic 0.22.1 can record emptying a file as deleting it; keep at least one line"
	conflictMessage        = "resolve the conflict markers in these files, then record:"
	nothingToRecordMessage = "the selected files match their recorded versions"

	adviceEmptyFile      = "add at least one line, then record"
	adviceMarkers        = "resolve the markers and record"
	adviceNoChanges      = "no unrecorded changes"
	adviceNotText        = "not a regular text file: record it with the CLI"
	adviceNotRegularFile = "not a regular file: record or restore it with the CLI"
	adviceUntrackedFile  = "move it out of the working copy, or add it to .atomicignore"
	adviceUseCLI         = "record or restore it with the CLI"
)

// alice is the identity the tests sign with.
var alice = repo.Identity{Name: "alice", Email: "alice@example.com", ID: "ID-ALICE"}

// onDisk is a fakeFiles holding each named file with the given text, its
// Stat size being the text's length.
func onDisk(t *testing.T, files map[string]string) *fakeFiles {
	t.Helper()
	f := &fakeFiles{reads: map[string]readResult{}, stats: map[string]statResult{}}
	for name, text := range files {
		f.reads[name] = readResult{doc: document(t, mustPath(t, name), text)}
		f.stats[name] = regular(int64(len(text)))
	}
	return f
}

// paths parses each name.
func paths(t *testing.T, names ...string) []workspace.Path {
	t.Helper()
	var out []workspace.Path
	for _, n := range names {
		out = append(out, mustPath(t, n))
	}
	return out
}

// hashed answers every Record call with a change of the given hash.
func hashed(hash string) func(context.Context, repo.RecordRequest) (repo.Change, error) {
	return func(_ context.Context, req repo.RecordRequest) (repo.Change, error) {
		return repo.Change{Hash: hash, Message: req.Message}, nil
	}
}

func TestRecordDirtyModel(t *testing.T) {
	t.Parallel()
	type file struct {
		status, code, text string
		noEntry            bool
	}
	cases := []struct {
		name     string
		files    map[string]file
		selected []string
		reason   editor.Reason // 0: recorded
		message  string
		blockers []editor.Blocker
	}{
		{
			name:     "an M file is recorded",
			files:    map[string]file{"a.md": {status: "modified", code: "M", text: "one\n"}},
			selected: []string{"a.md"},
		},
		{
			name:     "an A file is recorded",
			files:    map[string]file{"new.md": {status: "added", code: "A", text: "one\n"}},
			selected: []string{"new.md"},
		},
		{
			name:     "an M file whose marker-like lines are not markers is recorded",
			files:    map[string]file{"a.md": {status: "modified", code: "M", text: "one\n  >>>>>>> 1\n<<<<<<< 1\n======= 1 [HASH]\n"}},
			selected: []string{"a.md"},
		},
		{
			name:     "a C file is NotRecordable",
			files:    map[string]file{"c.md": {status: "conflicted", code: "C", text: ">>>>>>> 1\n"}},
			selected: []string{"c.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{{Path: "c.md", Code: "C", Advice: adviceMarkers}},
		},
		{
			name:     "a zero-byte M file is EmptyFile",
			files:    map[string]file{"a.md": {status: "modified", code: "M", text: ""}},
			selected: []string{"a.md"},
			reason:   editor.EmptyFile,
			message:  emptyFileMessage,
			blockers: []editor.Blocker{{Path: "a.md", Code: "M", Advice: adviceEmptyFile}},
		},
		{
			name:     "an M file with a marker on its third line is ConflictMarkers",
			files:    map[string]file{"a.md": {status: "modified", code: "M", text: "one\ntwo\n>>>>>>> 1\nthree\n"}},
			selected: []string{"a.md"},
			reason:   editor.ConflictMarkers,
			message:  conflictMessage,
			blockers: []editor.Blocker{{Path: "a.md", Code: "M", Advice: adviceMarkers}},
		},
		{
			name:     "a ? file is NotRecordable",
			files:    map[string]file{"u.md": {status: "untracked", code: "?", text: "one\n"}},
			selected: []string{"u.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{{Path: "u.md", Code: "?", Advice: adviceUntrackedFile}},
		},
		{
			name:     "a D file is NotRecordable",
			files:    map[string]file{"gone.md": {status: "deleted", code: "D"}},
			selected: []string{"gone.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{{Path: "gone.md", Code: "D", Advice: adviceUseCLI}},
		},
		{
			name:     "a path with no entry is NotRecordable",
			files:    map[string]file{"same.md": {noEntry: true, text: "one\n"}},
			selected: []string{"same.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{{Path: "same.md", Advice: adviceNoChanges}},
		},
		{
			name: "NotRecordable wins over EmptyFile and lists only its own paths",
			files: map[string]file{
				"empty.md": {status: "modified", code: "M", text: ""},
				"u.md":     {status: "untracked", code: "?", text: "one\n"},
			},
			selected: []string{"empty.md", "u.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{{Path: "u.md", Code: "?", Advice: adviceUntrackedFile}},
		},
		{
			name: "EmptyFile wins over ConflictMarkers",
			files: map[string]file{
				"markers.md": {status: "modified", code: "M", text: ">>>>>>> 1\n"},
				"empty.md":   {status: "added", code: "A", text: ""},
			},
			selected: []string{"markers.md", "empty.md"},
			reason:   editor.EmptyFile,
			message:  emptyFileMessage,
			blockers: []editor.Blocker{{Path: "empty.md", Code: "A", Advice: adviceEmptyFile}},
		},
		{
			name: "every NotRecordable path is listed, in request order",
			files: map[string]file{
				"b.md":  {status: "deleted", code: "D"},
				"ok.md": {status: "modified", code: "M", text: "one\n"},
				"a.md":  {noEntry: true},
			},
			selected: []string{"b.md", "ok.md", "a.md"},
			reason:   editor.NotRecordable,
			message:  notRecordableMessage,
			blockers: []editor.Blocker{
				{Path: "b.md", Code: "D", Advice: adviceUseCLI},
				{Path: "a.md", Advice: adviceNoChanges},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var entries []repo.StatusEntry
			onDiskFiles := map[string]string{}
			for _, name := range tc.selected {
				fl := tc.files[name]
				if !fl.noEntry {
					entries = append(entries, entry(name, fl.status, fl.code))
				}
				if fl.status != "deleted" {
					onDiskFiles[name] = fl.text
				}
			}
			r := &fakeRepo{statuses: []statusResult{{st: status("dev", entries...)}}, whoami: alice, onRecord: hashed("H1")}
			f := onDisk(t, onDiskFiles)
			s := newService(t, config(r, f))

			got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "msg", Paths: paths(t, tc.selected...)})
			if tc.reason == 0 {
				require.NoError(t, err)
				require.Equal(t, editor.Recorded{Hash: "H1", Message: "msg", View: "dev", Identity: alice, Paths: paths(t, tc.selected...)}, got)
				require.Equal(t, []repo.RecordRequest{{Identity: "alice", Message: "msg", Paths: tc.selected}}, r.Records())
				return
			}
			ref := asRefusal(t, err)
			require.Equal(t, tc.reason, ref.Reason)
			require.Equal(t, tc.message, ref.Message)
			require.Equal(t, tc.blockers, ref.Entries)
			require.Nil(t, ref.Atomic)
			require.Empty(t, r.Records(), "a refusal never records")
		})
	}
}

func TestRecordPathChecks(t *testing.T) {
	t.Parallel()
	const name = "a.md"
	cases := []struct {
		name   string
		stat   statResult
		read   readResult
		advice string
		ops    []string // Files calls
	}{
		{
			name:   "Stat says not regular",
			stat:   statResult{err: fmt.Errorf("lstat %s: %w", name, workspace.ErrNotRegular)},
			advice: adviceNotRegularFile,
			ops:    []string{"Stat"},
		},
		{
			name:   "Stat says missing",
			stat:   statResult{err: fmt.Errorf("lstat %s: %w", name, fs.ErrNotExist)},
			advice: adviceNotRegularFile,
			ops:    []string{"Stat"},
		},
		{
			name:   "Stat gives a directory",
			stat:   statResult{info: fileInfo{size: 4096, mode: fs.ModeDir | 0o755}},
			advice: adviceNotRegularFile,
			ops:    []string{"Stat"},
		},
		{
			name:   "Read says not text",
			stat:   regular(3),
			read:   readResult{err: workspace.ErrNotText},
			advice: adviceNotText,
			ops:    []string{"Stat", "Read"},
		},
		{
			name:   "Read says too large",
			stat:   regular(3),
			read:   readResult{err: fmt.Errorf("%w: larger than 1 bytes", workspace.ErrTooLarge)},
			advice: adviceNotText,
			ops:    []string{"Stat", "Read"},
		},
		{
			name:   "Read says not regular",
			stat:   regular(3),
			read:   readResult{err: workspace.ErrNotRegular},
			advice: adviceNotText,
			ops:    []string{"Stat", "Read"},
		},
		{
			name:   "Read says missing",
			stat:   regular(3),
			read:   readResult{err: fs.ErrNotExist},
			advice: adviceNotText,
			ops:    []string{"Stat", "Read"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}, whoami: alice}
			f := &fakeFiles{stats: map[string]statResult{name: tc.stat}, reads: map[string]readResult{name: tc.read}}
			s := newService(t, config(r, f))

			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "msg", Paths: paths(t, name)})
			ref := asRefusal(t, err)
			require.Equal(t, editor.NotRecordable, ref.Reason)
			require.Equal(t, notRecordableMessage, ref.Message)
			require.Equal(t, []editor.Blocker{{Path: name, Code: "M", Advice: tc.advice}}, ref.Entries)
			require.Equal(t, tc.ops, f.Ops())
			require.Empty(t, r.Records())
		})
	}
}

func TestRecordPathChecksFail(t *testing.T) {
	t.Parallel()
	const name = "secret/plan.md"
	boom := errors.New("open " + name + ": input/output error")
	cases := map[string]*fakeFiles{
		"Stat": {stats: map[string]statResult{name: {err: boom}}},
		"Read": {stats: map[string]statResult{name: regular(3)}, reads: map[string]readResult{name: {err: boom}}},
	}
	for op, f := range cases {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}, whoami: alice}
			s := newService(t, config(r, f))

			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "msg", Paths: paths(t, name)})
			require.ErrorIs(t, err, boom)
			var ref *editor.Refusal
			require.False(t, errors.As(err, &ref), "a failure, not a refusal")
			require.NotContains(t, err.Error(), name)
			require.NotContains(t, err.Error(), "plan")
			require.Empty(t, r.Records())
		})
	}
}

func TestRecordSelectedOnly(t *testing.T) {
	t.Parallel()
	r := &fakeRepo{
		statuses: []statusResult{{st: status("dev",
			entry("a.md", "modified", "M"),
			entry("b.md", "added", "A"),
			entry("c.md", "modified", "M"),
			entry("d.md", "added", "A"),
		)}},
		whoami:   alice,
		onRecord: hashed("XH5475WV6QIVFULLHASH"),
	}
	f := onDisk(t, map[string]string{"a.md": "a\n", "b.md": "b\n", "c.md": "c\n", "d.md": "d\n"})
	s := newService(t, config(r, f))

	got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "tidy up", Paths: paths(t, "d.md", "a.md")})
	require.NoError(t, err)
	require.Equal(t, editor.Recorded{
		Hash:     "XH5475WV6QIVFULLHASH",
		Message:  "tidy up",
		View:     "dev",
		Identity: alice,
		Paths:    paths(t, "d.md", "a.md"),
	}, got)
	require.Equal(t, []repo.RecordRequest{{Identity: "alice", Message: "tidy up", Paths: []string{"d.md", "a.md"}}}, r.Records())
	require.Equal(t, []string{"Stat", "Read", "Stat", "Read"}, f.Ops())
}

// TestRecordFence checks sidecar design SD15: the record carries, as
// Expected, the State of the Status that Record read under its own semaphore
// just before recording, and not that of an earlier read.
func TestRecordFence(t *testing.T) {
	t.Parallel()
	withState := func(state string) repo.Status {
		st := status("dev", entry("a.md", "modified", "M"))
		st.State = state
		return st
	}
	r := &fakeRepo{
		statuses: []statusResult{
			{st: withState("EARLIERSTATE")},
			{st: withState("RECORDSTATE")},
		},
		whoami:   alice,
		onRecord: hashed("H"),
	}
	s := newService(t, config(r, onDisk(t, map[string]string{"a.md": "a\n"})))

	_, err := r.Status(t.Context()) // an earlier read, outside Record
	require.NoError(t, err)
	got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
	require.NoError(t, err)
	require.Equal(t, []repo.RecordRequest{{Identity: "alice", Message: "m", Paths: []string{"a.md"}, Expected: "RECORDSTATE"}}, r.Records())
	require.Equal(t, editor.Recorded{Hash: "H", Message: "m", View: "dev", Identity: alice, Paths: paths(t, "a.md")}, got)
	require.Equal(t, []string{"Status", "Status", "Whoami", "Record"}, r.Ops())
}

func TestRecordSelection(t *testing.T) {
	t.Parallel()
	t.Run("a repeated path is passed once, at its first position", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"), entry("b.md", "modified", "M"))}},
			whoami:   alice,
			onRecord: hashed("H"),
		}
		f := onDisk(t, map[string]string{"a.md": "a\n", "b.md": "b\n"})
		s := newService(t, config(r, f))

		got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "b.md", "a.md", "b.md", "a.md")})
		require.NoError(t, err)
		require.Equal(t, paths(t, "b.md", "a.md"), got.Paths)
		require.Equal(t, []repo.RecordRequest{{Identity: "alice", Message: "m", Paths: []string{"b.md", "a.md"}}}, r.Records())
		require.Equal(t, []string{"Stat", "Read", "Stat", "Read"}, f.Ops(), "each kept path is checked once")
	})
	t.Run("a repeated refused path is listed once", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}, whoami: alice}
		s := newService(t, config(r, &fakeFiles{}))

		_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md", "a.md")})
		ref := asRefusal(t, err)
		require.Equal(t, []editor.Blocker{{Path: "a.md", Advice: adviceNoChanges}}, ref.Entries)
	})
	t.Run("an empty selection is NothingSelected", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}, whoami: alice}
		f := &fakeFiles{}
		s := newService(t, config(r, f))

		_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m"})
		ref := asRefusal(t, err)
		require.Equal(t, editor.NothingSelected, ref.Reason)
		require.Equal(t, nothingSelectedMessage, ref.Message)
		require.Equal(t, []string{"Status"}, r.Ops(), "nothing after the refusing gate is called")
		require.Empty(t, f.Ops())
	})
	t.Run("a view mismatch is ViewChanged, before the selection is looked at", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{statuses: []statusResult{{st: status("feature", entry("a.md", "modified", "M"))}}, whoami: alice}
		f := onDisk(t, map[string]string{"a.md": "a\n"})
		s := newService(t, config(r, f))

		for _, sel := range [][]workspace.Path{nil, paths(t, "a.md")} {
			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: sel})
			ref := asRefusal(t, err)
			require.Equal(t, editor.ViewChanged, ref.Reason)
			require.Equal(t, "the current view changed outside the editor (now feature); reload", ref.Message)
		}
		require.Equal(t, []string{"Status", "Status"}, r.Ops())
		require.Empty(t, f.Ops())
	})
}

func TestRecordIdentity(t *testing.T) {
	t.Parallel()
	t.Run("Config.Identity is resolved by name and Whoami isn't called", func(t *testing.T) {
		t.Parallel()
		work := repo.Identity{Name: "alice-work", Email: "alice@work.example"}
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
			byName:   work,
			whoami:   alice,
			onRecord: hashed("H"),
		}
		c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
		c.Identity = "alice-work"
		s := newService(t, c)

		got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		require.NoError(t, err)
		require.Equal(t, work, got.Identity)
		require.Equal(t, "alice-work", r.Records()[0].Identity)
		require.Equal(t, []string{"Status", "IdentityByName", "Record"}, r.Ops())
		require.Equal(t, "alice-work", r.Calls()[1].Arg)
	})
	t.Run("unset, Whoami's identity signs", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
			whoami:   alice,
			onRecord: hashed("H"),
		}
		s := newService(t, config(r, onDisk(t, map[string]string{"a.md": "a\n"})))

		got, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		require.NoError(t, err)
		require.Equal(t, alice, got.Identity)
		require.Equal(t, "alice", r.Records()[0].Identity)
		require.Equal(t, []string{"Status", "Whoami", "Record"}, r.Ops())
	})
	missing := map[string]func(r *fakeRepo, c *editor.Config){
		"ErrNoIdentity from Whoami": func(r *fakeRepo, _ *editor.Config) {
			r.whoamiErr = repo.ErrNoIdentity
		},
		"ErrIdentityNotFound from IdentityByName": func(r *fakeRepo, c *editor.Config) {
			r.byNameErr = fmt.Errorf("identity: %w", repo.ErrIdentityNotFound)
			c.Identity = "nobody"
		},
		"ErrNoIdentity from IdentityByName": func(r *fakeRepo, c *editor.Config) {
			r.byNameErr = repo.ErrNoIdentity
			c.Identity = "nobody"
		},
	}
	for name, set := range missing {
		t.Run(name+" is NoIdentity", func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}}
			f := onDisk(t, map[string]string{"a.md": "a\n"})
			c := config(r, f)
			set(r, &c)
			s := newService(t, c)

			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
			ref := asRefusal(t, err)
			require.Equal(t, editor.NoIdentity, ref.Reason)
			require.Equal(t, noIdentityMessage, ref.Message)
			require.Nil(t, ref.Atomic)
			require.Empty(t, f.Ops(), "no file is checked")
			require.Empty(t, r.Records())
		})
	}
	t.Run("any other identity error is a failure", func(t *testing.T) {
		t.Parallel()
		boom := &repo.Error{Op: "identity", Kind: repo.Internal, Exit: 1}
		r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}, whoamiErr: boom}
		f := onDisk(t, map[string]string{"a.md": "a\n"})
		s := newService(t, config(r, f))

		_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		var ref *editor.Refusal
		require.False(t, errors.As(err, &ref))
		var re *repo.Error
		require.ErrorAs(t, err, &re)
		require.Same(t, boom, re)
		require.Empty(t, f.Ops())
		require.Empty(t, r.Records())
	})
	t.Run("an identity failure doesn't name the identity", func(t *testing.T) {
		t.Parallel()
		boom := &repo.Error{Op: "identity", Kind: repo.Internal, Exit: 1}
		r := &fakeRepo{
			statuses:  []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
			byNameErr: fmt.Errorf("identity %q: %w", "alice-work", boom),
		}
		c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
		c.Identity = "alice-work"
		s := newService(t, c)

		_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		var re *repo.Error
		require.ErrorAs(t, err, &re)
		require.Same(t, boom, re)
		require.NotContains(t, err.Error(), "alice-work")
	})
}

func TestRecordStatusFails(t *testing.T) {
	t.Parallel()
	boom := &repo.Error{Op: "status", Kind: repo.Internal, Exit: 1}
	r := &fakeRepo{statuses: []statusResult{{err: fmt.Errorf("status of %s: %w", "secret/plan.md", boom)}}, whoami: alice}
	f := onDisk(t, map[string]string{"secret/plan.md": "a\n"})
	s := newService(t, config(r, f))

	_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "the plan", Paths: paths(t, "secret/plan.md")})
	var ref *editor.Refusal
	require.False(t, errors.As(err, &ref), "a failure, not a refusal")
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Same(t, boom, re)
	for _, secret := range []string{"secret/plan.md", "plan", "alice"} {
		require.NotContains(t, err.Error(), secret)
	}
	require.Equal(t, []string{"Status"}, r.Ops())
	require.Empty(t, f.Ops())
}

func TestRecordAtomicAnswers(t *testing.T) {
	t.Parallel()
	const (
		message = "the confidential launch plan"
		name    = "secret/launch.md"
	)
	cases := []struct {
		kind    repo.Kind
		reason  editor.Reason // 0: a failure
		message string
	}{
		{repo.NothingToRecord, editor.NothingToRecord, nothingToRecordMessage},
		{repo.ConflictMarkers, editor.ConflictMarkers, conflictMessage},
		{repo.IdentityMissing, editor.NoIdentity, "the identity alice doesn't exist on this machine"},
		{repo.Locked, editor.Locked, lockedMessage},
		{repo.Timeout, 0, ""},
		{repo.Internal, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.kind.String(), func(t *testing.T) {
			t.Parallel()
			atomicErr := &repo.Error{Op: "record", Kind: tc.kind, Message: name + ": " + message, Exit: 1, Err: errors.New("exit status 1")}
			r := &fakeRepo{
				statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}},
				whoami:   alice,
				onRecord: func(context.Context, repo.RecordRequest) (repo.Change, error) {
					return repo.Change{}, fmt.Errorf("run: %w", atomicErr)
				},
			}
			s := newService(t, config(r, onDisk(t, map[string]string{name: "x\n"})))

			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: message, Paths: paths(t, name)})
			require.Error(t, err)
			require.Len(t, r.Records(), 1)
			if tc.reason != 0 {
				ref := asRefusal(t, err)
				require.Equal(t, tc.reason, ref.Reason)
				require.Equal(t, tc.message, ref.Message)
				require.Same(t, atomicErr, ref.Atomic)
				return
			}
			var ref *editor.Refusal
			require.False(t, errors.As(err, &ref), "a failure, not a refusal")
			var re *repo.Error
			require.ErrorAs(t, err, &re)
			require.Same(t, atomicErr, re)
			for _, secret := range []string{message, "confidential", name, "launch", alice.Name} {
				require.NotContains(t, err.Error(), secret)
			}
		})
	}
}

func TestRecordContext(t *testing.T) {
	t.Parallel()
	for identity, lookup := range map[string]string{"alice": "IdentityByName", "": "Whoami"} {
		t.Run("the reads run under the request context with CLITimeout, via "+lookup, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}, byName: alice, whoami: alice, onRecord: hashed("H")}
				c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
				c.Identity = identity
				s := newService(t, c)

				_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
				require.NoError(t, err)
				calls := r.Calls()
				require.Equal(t, []string{"Status", lookup, "Record"}, r.Ops())
				for _, call := range calls {
					require.True(t, call.HasDeadline, call.Op)
					require.Equal(t, start.Add(c.CLITimeout), call.Deadline, call.Op)
					require.NoError(t, call.Err, call.Op)
				}
			})
		})
	}
	t.Run("a cancelled request context reaches the reads", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}}, whoami: alice}
		s := newService(t, config(r, onDisk(t, map[string]string{"a.md": "a\n"})))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := s.Record(ctx, editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		require.NoError(t, err, "the fakes ignore their context")
		calls := r.Calls()
		require.Equal(t, []string{"Status", "Whoami", "Record"}, r.Ops())
		require.ErrorIs(t, calls[0].Err, context.Canceled)
		require.ErrorIs(t, calls[1].Err, context.Canceled)
		require.NoError(t, calls[2].Err, "the record doesn't derive from the request")
	})
	t.Run("cancelling the request context doesn't cancel the record", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var start time.Time
			r := &fakeRepo{
				statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
				whoami:   alice,
				onRecord: func(rctx context.Context, _ repo.RecordRequest) (repo.Change, error) {
					start = time.Now()
					cancel()
					return repo.Change{Hash: "H"}, rctx.Err()
				},
			}
			c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
			s := newService(t, c)

			got, err := s.Record(ctx, editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
			require.NoError(t, err)
			require.Equal(t, "H", got.Hash)
			rec := r.Calls()[2]
			require.Equal(t, "Record", rec.Op)
			require.NoError(t, rec.Err, "the request's cancellation didn't reach the record")
			require.True(t, rec.HasDeadline)
			require.Equal(t, start.Add(c.CLITimeout), rec.Deadline)
		})
	})
	t.Run("cancelling Lifetime cancels the record", func(t *testing.T) {
		t.Parallel()
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
			whoami:   alice,
		}
		c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
		lifetime, stop := context.WithCancel(context.Background())
		defer stop()
		c.Lifetime = lifetime
		r.onRecord = func(rctx context.Context, _ repo.RecordRequest) (repo.Change, error) {
			require.NoError(t, rctx.Err(), "Lifetime is live when the record starts")
			stop() // shutdown begins while atomic runs
			return repo.Change{}, rctx.Err()
		}
		s := newService(t, c)

		_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
		require.ErrorIs(t, err, context.Canceled)
		calls := r.Calls()
		require.NoError(t, calls[0].Err, "the reads don't derive from Lifetime")
		require.ErrorIs(t, calls[2].Err, context.Canceled)
	})
}

func TestRecordPushState(t *testing.T) {
	t.Parallel()
	before := viewList("dev", view("dev", "", "S1", 3))
	after := viewList("dev", view("dev", "", "S2", 5))
	for _, cloned := range []bool{true, false} {
		t.Run(fmt.Sprintf("cloned=%t", cloned), func(t *testing.T) {
			t.Parallel()
			r := &fakeRepo{
				statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
				whoami:   alice,
				views:    before,
			}
			r.onRecord = func(context.Context, repo.RecordRequest) (repo.Change, error) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.views = after
				return repo.Change{Hash: "H"}, nil
			}
			c := config(r, onDisk(t, map[string]string{"a.md": "a\n"}))
			if cloned {
				c.Cloned = &before
			}
			s := newService(t, c)

			want := editor.PushStateUnknown
			if cloned {
				want = editor.PushStatePushed
			}
			dev := infoByName(t, overview(t, s, false).Views, "dev")
			require.Equal(t, want, dev.Push)

			_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
			require.NoError(t, err)

			dev = infoByName(t, overview(t, s, false).Views, "dev")
			if cloned {
				require.Equal(t, editor.PushStateUnpushed, dev.Push)
				require.Equal(t, 2, dev.Unpushed)
				return
			}
			require.Equal(t, editor.PushStateUnknown, dev.Push)
			require.Zero(t, dev.Unpushed)
		})
	}
}

func TestRecordBusy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "a.md"
		p := mustPath(t, name)
		unblock := make(chan struct{})
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}},
			whoami:   alice,
			onStatus: func(_ context.Context, n int) {
				if n == 0 {
					<-unblock
				}
			},
		}
		f := onDisk(t, map[string]string{name: "a\n"})
		c := config(r, f)
		s := newService(t, c)

		first := make(chan error, 1)
		go func() {
			_, err := s.Open(context.Background(), p)
			first <- err
		}()
		synctest.Wait()

		type result struct {
			err error
			at  time.Time
		}
		start := time.Now()
		second := make(chan result, 1)
		go func() {
			_, err := s.Record(context.Background(), editor.RecordRequest{View: "dev", Message: "m", Paths: []workspace.Path{p}})
			second <- result{err: err, at: time.Now()}
		}()
		res := <-second
		ref := asRefusal(t, res.err)
		require.Equal(t, editor.Busy, ref.Reason)
		require.Equal(t, "busy with open; try again", ref.Message)
		require.Equal(t, start.Add(c.LockWait), res.at, "Record waited LockWait")
		require.Empty(t, r.Calls(), "the first Status is still running and Record called no Repo method")
		require.Empty(t, f.Ops(), "Record called no Files method")

		close(unblock)
		require.NoError(t, <-first)
	})
}

func TestRecordHoldsTheSemaphore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry("a.md", "modified", "M"))}},
			whoami:   alice,
			onRecord: func(context.Context, repo.RecordRequest) (repo.Change, error) {
				<-unblock
				return repo.Change{Hash: "H"}, nil
			},
		}
		s := newService(t, config(r, onDisk(t, map[string]string{"a.md": "a\n"})))

		done := make(chan error, 1)
		go func() {
			_, err := s.Record(context.Background(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, "a.md")})
			done <- err
		}()
		synctest.Wait()

		_, err := s.Tree(context.Background())
		ref := asRefusal(t, err)
		require.Equal(t, editor.Busy, ref.Reason)
		require.Equal(t, "busy with record; try again", ref.Message)

		close(unblock)
		require.NoError(t, <-done)

		start := time.Now()
		_, err = s.Record(context.Background(), editor.RecordRequest{View: "dev", Message: "m"})
		require.Equal(t, editor.NothingSelected, asRefusal(t, err).Reason)
		_, err = s.Tree(context.Background())
		require.NoError(t, err, "the semaphore was released after a success and after a refusal")
		require.Equal(t, start, time.Now(), "no call waited for the semaphore")
	})
}

func TestRecordEmptiedAfterStat(t *testing.T) {
	t.Parallel()
	const name = "a.md"
	r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}, whoami: alice}
	f := &fakeFiles{
		stats: map[string]statResult{name: regular(3)},
		reads: map[string]readResult{name: {doc: document(t, mustPath(t, name), "")}},
	}
	s := newService(t, config(r, f))

	_, err := s.Record(t.Context(), editor.RecordRequest{View: "dev", Message: "m", Paths: paths(t, name)})
	ref := asRefusal(t, err)
	require.Equal(t, editor.EmptyFile, ref.Reason)
	require.Equal(t, emptyFileMessage, ref.Message)
	require.Equal(t, []editor.Blocker{{Path: name, Code: "M", Advice: adviceEmptyFile}}, ref.Entries)
	require.Empty(t, r.Records())
}
