package workspace_test

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

const tempSuffix = ".atomic-doc-editor~"

// openRoot opens a fresh temp directory as the test's own edge.
func openRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// put writes data to name inside root, creating its parent directories.
func put(t *testing.T, root *os.Root, name, data string) {
	t.Helper()
	name = filepath.FromSlash(name)
	if dir := filepath.Dir(name); dir != "." {
		require.NoError(t, root.MkdirAll(dir, 0o755))
	}
	require.NoError(t, root.WriteFile(name, []byte(data), 0o644))
}

// get reads name from root.
func get(t *testing.T, root *os.Root, name string) string {
	t.Helper()
	b, err := root.ReadFile(filepath.FromSlash(name))
	require.NoError(t, err)
	return string(b)
}

func mustPath(t *testing.T, s string) workspace.Path {
	t.Helper()
	p, err := workspace.ParsePath(s)
	require.NoError(t, err)
	return p
}

func newWorkspace(t *testing.T, tree workspace.Tree, maxFileBytes int64, maxEntries int) *workspace.Workspace {
	t.Helper()
	w, err := workspace.New(tree, maxFileBytes, maxEntries)
	require.NoError(t, err)
	return w
}

// temps lists the names in dir, inside root, that end in the temp suffix.
func temps(t *testing.T, root *os.Root, dir string) []string {
	t.Helper()
	entries, err := fs.ReadDir(root.FS(), dir)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), tempSuffix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// spyTree is a Tree over a real *os.Root that records every call, can make
// Rename fail, can make ReadFile return more bytes than are on disk, and can
// swap in another FS for the walk. It holds the root in a named field rather
// than embedding it.
type spyTree struct {
	root      *os.Root
	calls     []string
	renameErr error
	readExtra []byte
	fsys      fs.FS
}

func (s *spyTree) record(op, name string) { s.calls = append(s.calls, op+" "+name) }

func (s *spyTree) Lstat(name string) (fs.FileInfo, error) {
	s.record("Lstat", name)
	return s.root.Lstat(name)
}

func (s *spyTree) ReadFile(name string) ([]byte, error) {
	s.record("ReadFile", name)
	b, err := s.root.ReadFile(name)
	return append(b, s.readExtra...), err
}

func (s *spyTree) OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error) {
	s.record("OpenFile", name)
	return s.root.OpenFile(name, flag, perm)
}

func (s *spyTree) Chmod(name string, mode fs.FileMode) error {
	s.record("Chmod", name)
	return s.root.Chmod(name, mode)
}

func (s *spyTree) Rename(oldname, newname string) error {
	s.record("Rename", oldname)
	if s.renameErr != nil {
		return s.renameErr
	}
	return s.root.Rename(oldname, newname)
}

func (s *spyTree) Remove(name string) error {
	s.record("Remove", name)
	return s.root.Remove(name)
}

func (s *spyTree) FS() fs.FS {
	if s.fsys != nil {
		return s.fsys
	}
	return s.root.FS()
}

// ops reports which kinds of call the spy saw.
func (s *spyTree) ops() map[string]bool {
	out := map[string]bool{}
	for _, c := range s.calls {
		op, _, _ := strings.Cut(c, " ")
		out[op] = true
	}
	return out
}

func TestNew(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	cases := []struct {
		name         string
		tree         workspace.Tree
		maxFileBytes int64
		maxEntries   int
	}{
		{"nil tree", nil, 1, 1},
		{"zero maxFileBytes", root, 0, 1},
		{"negative maxFileBytes", root, -1, 1},
		{"zero maxEntries", root, 1, 0},
		{"negative maxEntries", root, 1, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, err := workspace.New(tc.tree, tc.maxFileBytes, tc.maxEntries)
			require.Error(t, err)
			require.Nil(t, w)
		})
	}

	w, err := workspace.New(root, 1, 1)
	require.NoError(t, err)
	require.NotNil(t, w)
}

func TestLstatChain(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "file.txt", "hello\n")
	put(t, root, "dir/inner.txt", "inner\n")
	require.NoError(t, root.Symlink("file.txt", "link-file.txt"))
	require.NoError(t, root.Symlink("dir", "link"))
	require.NoError(t, root.Symlink("../outside", "escape.txt"))
	require.NoError(t, root.Symlink(filepath.Join(root.Name(), "file.txt"), "abs.txt"))
	w := newWorkspace(t, root, 1<<20, 100)

	ops := []struct {
		name string
		run  func(p workspace.Path) error
	}{
		{"Read", func(p workspace.Path) error { _, err := w.Read(p); return err }},
		{"Write", func(p workspace.Path) error {
			// The base is right whenever the bytes can be read at all, so
			// only the Lstat chain can refuse.
			base := ""
			if raw, err := root.ReadFile(filepath.FromSlash(p.String())); err == nil {
				base = sha(string(raw))
			}
			_, err := w.Write(p, base, "x")
			return err
		}},
		{"Stat", func(p workspace.Path) error { _, err := w.Stat(p); return err }},
	}
	cases := []struct {
		path string
		want error
	}{
		{"link-file.txt", workspace.ErrNotRegular},
		{"link/inner.txt", workspace.ErrNotRegular},
		{"escape.txt", workspace.ErrNotRegular},
		{"abs.txt", workspace.ErrNotRegular},
		{"dir", workspace.ErrNotRegular},
		{"file.txt/x", workspace.ErrNotRegular},
		{"missing.txt", fs.ErrNotExist},
		{"nodir/x.txt", fs.ErrNotExist},
		{"dir/missing.txt", fs.ErrNotExist},
	}
	for _, op := range ops {
		for _, tc := range cases {
			err := op.run(mustPath(t, tc.path))
			require.ErrorIs(t, err, tc.want, "%s(%q)", op.name, tc.path)
		}
		require.ErrorIs(t, op.run(workspace.Path{}), fs.ErrNotExist, "%s of the zero Path", op.name)
		require.NoError(t, op.run(mustPath(t, "dir/inner.txt")), "%s of a regular file", op.name)
	}
	require.Equal(t, "x", get(t, root, "dir/inner.txt"))
	require.Equal(t, "hello\n", get(t, root, "file.txt"))
}

func TestLstatChain_osNames(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "a/b/c.txt", "c\n")
	spy := &spyTree{root: root}
	w := newWorkspace(t, spy, 1<<20, 100)

	info, err := w.Stat(mustPath(t, "a/b/c.txt"))
	require.NoError(t, err)
	require.Equal(t, "c.txt", info.Name())
	require.Equal(t, []string{
		"Lstat " + filepath.FromSlash("a"),
		"Lstat " + filepath.FromSlash("a/b"),
		"Lstat " + filepath.FromSlash("a/b/c.txt"),
	}, spy.calls, "Stat runs the Lstat chain only, with OS names")
}

func TestRead(t *testing.T) {
	t.Parallel()

	t.Run("size limit", func(t *testing.T) {
		t.Parallel()
		root := openRoot(t)
		put(t, root, "big.txt", "123456789")
		put(t, root, "fits.txt", "12345678")
		spy := &spyTree{root: root}
		w := newWorkspace(t, spy, 8, 100)

		_, err := w.Read(mustPath(t, "big.txt"))
		require.ErrorIs(t, err, workspace.ErrTooLarge)
		require.False(t, spy.ops()["ReadFile"], "a file over the limit is never read")

		d, err := w.Read(mustPath(t, "fits.txt"))
		require.NoError(t, err)
		require.Equal(t, "12345678", d.Text)
	})

	t.Run("file grew", func(t *testing.T) {
		t.Parallel()
		root := openRoot(t)
		put(t, root, "grows.txt", "12345678")
		w := newWorkspace(t, &spyTree{root: root, readExtra: []byte("9")}, 8, 100)
		_, err := w.Read(mustPath(t, "grows.txt"))
		require.ErrorIs(t, err, workspace.ErrTooLarge)
	})

	t.Run("not text", func(t *testing.T) {
		t.Parallel()
		root := openRoot(t)
		put(t, root, "bin", "a\xffb")
		w := newWorkspace(t, root, 1<<20, 100)
		_, err := w.Read(mustPath(t, "bin"))
		require.ErrorIs(t, err, workspace.ErrNotText)
	})

	t.Run("crlf with bom", func(t *testing.T) {
		t.Parallel()
		root := openRoot(t)
		raw := "\xEF\xBB\xBFa\r\nb\r\n"
		put(t, root, "docs/win.txt", raw)
		w := newWorkspace(t, root, 1<<20, 100)
		d, err := w.Read(mustPath(t, "docs/win.txt"))
		require.NoError(t, err)
		require.Equal(t, "docs/win.txt", d.Path.String())
		require.Equal(t, workspace.CRLF, d.EOL)
		require.True(t, d.BOM)
		require.Equal(t, "a\nb\n", d.Text)
		require.Equal(t, sha(raw), d.Base)
		require.Equal(t, int64(len(raw)), d.Size)
		require.Empty(t, d.ReadOnly)
	})

	t.Run("mixed line endings", func(t *testing.T) {
		t.Parallel()
		root := openRoot(t)
		put(t, root, "mixed.txt", "a\r\nb\n")
		w := newWorkspace(t, root, 1<<20, 100)
		d, err := w.Read(mustPath(t, "mixed.txt"))
		require.NoError(t, err)
		require.Equal(t, "mixed line endings", d.ReadOnly)
	})
}

func TestWrite_keepsMode(t *testing.T) {
	t.Parallel()
	// 0o666 is one the usual umask of 022 would strip on create, so it shows
	// the temp file's Chmod runs.
	for _, mode := range []fs.FileMode{0o640, 0o755, 0o666} {
		root := openRoot(t)
		put(t, root, "docs/guide.md", "old\n")
		require.NoError(t, root.Chmod(filepath.FromSlash("docs/guide.md"), mode))
		w := newWorkspace(t, root, 1<<20, 100)

		d, err := w.Write(mustPath(t, "docs/guide.md"), sha("old\n"), "new\n")
		require.NoError(t, err)
		require.Equal(t, "docs/guide.md", d.Path.String())
		require.Equal(t, sha("new\n"), d.Base)
		require.Equal(t, "new\n", d.Text)
		require.Equal(t, "new\n", get(t, root, "docs/guide.md"))

		info, err := root.Lstat(filepath.FromSlash("docs/guide.md"))
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode().Perm())
		require.Empty(t, temps(t, root, "docs"))
	}
}

func TestWrite_lineEndings(t *testing.T) {
	t.Parallel()
	submitted := map[string]string{
		"lf":   "one\ntwo\n",
		"crlf": "one\r\ntwo\r\n",
		"cr":   "one\rtwo\r",
	}
	for name, text := range submitted {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := openRoot(t)
			put(t, root, "unix.txt", "x\n")
			put(t, root, "win.txt", "\xEF\xBB\xBFx\r\n")
			w := newWorkspace(t, root, 1<<20, 100)

			d, err := w.Write(mustPath(t, "unix.txt"), sha("x\n"), text)
			require.NoError(t, err)
			require.Equal(t, "one\ntwo\n", get(t, root, "unix.txt"))
			require.Equal(t, workspace.LF, d.EOL)
			require.False(t, d.BOM)

			want := "\xEF\xBB\xBFone\r\ntwo\r\n"
			d, err = w.Write(mustPath(t, "win.txt"), sha("\xEF\xBB\xBFx\r\n"), text)
			require.NoError(t, err)
			require.Equal(t, want, get(t, root, "win.txt"))
			require.Equal(t, workspace.CRLF, d.EOL)
			require.True(t, d.BOM)
			require.Equal(t, "one\ntwo\n", d.Text)
			require.Equal(t, sha(want), d.Base)
		})
	}
}

func TestWrite_refusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, raw, base, text string
		max                   int64
		want                  error
	}{
		{"stale base", "a\n", sha("other\n"), "b\n", 1 << 20, workspace.ErrStale},
		{"empty base", "a\n", "", "b\n", 1 << 20, workspace.ErrStale},
		{"too large", "a\n", sha("a\n"), "0123456789\n", 10, workspace.ErrTooLarge},
		{"current file too large", "0123456789\n", sha("0123456789\n"), "a\n", 10, workspace.ErrTooLarge},
		{"too large once encoded", "\xEF\xBB\xBFa\r\n", sha("\xEF\xBB\xBFa\r\n"), "abc\ndef\n", 12, workspace.ErrTooLarge},
		{"mixed line endings", "a\r\nb\n", sha("a\r\nb\n"), "c\n", 1 << 20, workspace.ErrReadOnly},
		{"binary", "a\x00b", sha("a\x00b"), "c\n", 1 << 20, workspace.ErrNotText},
		{"submitted text holds a NUL", "a\n", sha("a\n"), "a\x00\n", 1 << 20, workspace.ErrNotText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := openRoot(t)
			put(t, root, "f.txt", tc.raw)
			spy := &spyTree{root: root}
			w := newWorkspace(t, spy, tc.max, 100)

			_, err := w.Write(mustPath(t, "f.txt"), tc.base, tc.text)
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.raw, get(t, root, "f.txt"))
			ops := spy.ops()
			require.False(t, ops["OpenFile"] || ops["Chmod"] || ops["Rename"] || ops["Remove"], "a refusal writes nothing: %v", spy.calls)
		})
	}
}

func TestWrite_unchanged(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	raw := "\xEF\xBB\xBFsame\r\n"
	put(t, root, "f.txt", raw)
	spy := &spyTree{root: root}
	w := newWorkspace(t, spy, 1<<20, 100)
	before, err := root.Lstat("f.txt")
	require.NoError(t, err)

	d, err := w.Write(mustPath(t, "f.txt"), sha(raw), "same\r\n")
	require.NoError(t, err)
	require.Equal(t, "f.txt", d.Path.String())
	require.Equal(t, sha(raw), d.Base)
	require.Equal(t, "same\n", d.Text)
	ops := spy.ops()
	require.False(t, ops["OpenFile"] || ops["Chmod"] || ops["Rename"], "unchanged text writes nothing: %v", spy.calls)

	after, err := root.Lstat("f.txt")
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))

	_, err = w.Write(mustPath(t, "f.txt"), sha(raw), "changed\n")
	require.NoError(t, err)
	replaced, err := root.Lstat("f.txt")
	require.NoError(t, err)
	require.False(t, os.SameFile(before, replaced))
}

func TestWrite_leftoverTemp(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "docs/guide.md", "old\n")
	put(t, root, "docs/.guide.md"+tempSuffix, "leftover from a crash")
	w := newWorkspace(t, root, 1<<20, 100)

	_, err := w.Write(mustPath(t, "docs/guide.md"), sha("old\n"), "new\n")
	require.NoError(t, err)
	require.Equal(t, "new\n", get(t, root, "docs/guide.md"))
	require.Empty(t, temps(t, root, "docs"))
}

func TestWrite_tempName(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "docs/guide.md", "old\n")
	spy := &spyTree{root: root}
	w := newWorkspace(t, spy, 1<<20, 100)

	_, err := w.Write(mustPath(t, "docs/guide.md"), sha("old\n"), "new\n")
	require.NoError(t, err)
	tmp := filepath.FromSlash("docs/.guide.md" + tempSuffix)
	require.Equal(t, []string{
		"Lstat docs",
		"Lstat " + filepath.FromSlash("docs/guide.md"),
		"ReadFile " + filepath.FromSlash("docs/guide.md"),
		"Remove " + tmp,
		"OpenFile " + tmp,
		"Chmod " + tmp,
		"Rename " + tmp,
	}, spy.calls)
}

func TestWrite_renameFails(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "docs/guide.md", "old\n")
	renameErr := errors.New("rename failed")
	w := newWorkspace(t, &spyTree{root: root, renameErr: renameErr}, 1<<20, 100)

	_, err := w.Write(mustPath(t, "docs/guide.md"), sha("old\n"), "new\n")
	require.ErrorIs(t, err, renameErr)
	require.Equal(t, "old\n", get(t, root, "docs/guide.md"))
	require.Empty(t, temps(t, root, "docs"))
}

// listed flattens a Listing for comparison.
func listed(l workspace.Listing) []string {
	var out []string
	for _, e := range l.Entries {
		s := e.Path.String()
		if e.Dir {
			s += "/"
		}
		out = append(out, s)
	}
	return out
}

func TestList(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	for _, name := range []string{
		"README.md",
		"docs/guide.md",
		"docs/.vault/x.md",
		".vault/x.md",
		".Vault/y",
		".atomic/config.toml",
		".ATOMIC/z",
		"sub/.git/config",
		"nested/.git",
		"nested2/.atomic/f",
		"vendor/lib/.GIT/HEAD",
		"x/.atomic-sandbox/f",
		".guide.md" + tempSuffix,
		"-flag.txt",
	} {
		put(t, root, name, "content\n")
	}
	require.NoError(t, root.Symlink("README.md", "link.md"))
	w := newWorkspace(t, root, 1<<20, 100)

	l, err := w.List()
	require.NoError(t, err)
	require.False(t, l.Truncated)
	require.Equal(t, []string{
		"README.md",
		"docs/",
		"docs/.vault/",
		"docs/.vault/x.md",
		"docs/guide.md",
		"vendor/",
		"x/",
	}, listed(l))
}

func TestList_truncated(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		files     int
		truncated bool
	}{
		{3, false},
		{4, true},
	} {
		root := openRoot(t)
		for i := range tc.files {
			put(t, root, string(rune('a'+i))+".txt", "x")
		}
		w := newWorkspace(t, root, 1<<20, 3)
		l, err := w.List()
		require.NoError(t, err)
		require.Equal(t, []string{"a.txt", "b.txt", "c.txt"}, listed(l))
		require.Equal(t, tc.truncated, l.Truncated, "%d files", tc.files)
	}
}

// failDirFS is an fs.FS whose ReadDir fails for one directory.
type failDirFS struct {
	fsys fs.FS
	fail string
}

var errReadDir = errors.New("read dir failed")

func (f failDirFS) Open(name string) (fs.File, error) { return f.fsys.Open(name) }

func (f failDirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.fail {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errReadDir}
	}
	return fs.ReadDir(f.fsys, name)
}

func TestList_unreadableDirectory(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "a.txt", "x")
	put(t, root, "bad/b.txt", "x")
	put(t, root, "good/c.txt", "x")

	w := newWorkspace(t, &spyTree{root: root, fsys: failDirFS{fsys: root.FS(), fail: "bad"}}, 1<<20, 100)
	l, err := w.List()
	require.NoError(t, err)
	require.Equal(t, []string{"a.txt", "good/", "good/c.txt"}, listed(l))

	w = newWorkspace(t, &spyTree{root: root, fsys: failDirFS{fsys: root.FS(), fail: "."}}, 1<<20, 100)
	_, err = w.List()
	require.ErrorIs(t, err, errReadDir)
}

func TestSweepTemps(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, ".README.md"+tempSuffix, "leftover")
	put(t, root, "README.md", "keep")
	put(t, root, "docs/.guide.md"+tempSuffix, "leftover")
	put(t, root, "docs/guide.md", "keep")
	put(t, root, ".atomic/.x"+tempSuffix, "atomic's own")
	put(t, root, "dir"+tempSuffix+"/inner"+tempSuffix, "inside a suffixed directory")
	require.NoError(t, root.Symlink("README.md", "link"+tempSuffix))
	w := newWorkspace(t, root, 1<<20, 100)

	removed, err := w.SweepTemps()
	require.NoError(t, err)
	var got []string
	for _, p := range removed {
		got = append(got, p.String())
	}
	require.Equal(t, []string{".README.md" + tempSuffix, "docs/.guide.md" + tempSuffix}, got)

	for _, gone := range got {
		_, err := root.Lstat(filepath.FromSlash(gone))
		require.ErrorIs(t, err, fs.ErrNotExist, gone)
	}
	for _, kept := range []string{
		"README.md",
		"docs/guide.md",
		".atomic/.x" + tempSuffix,
		"dir" + tempSuffix,
		path.Join("dir"+tempSuffix, "inner"+tempSuffix),
		"link" + tempSuffix,
	} {
		_, err := root.Lstat(filepath.FromSlash(kept))
		require.NoError(t, err, kept)
	}

	removed, err = w.SweepTemps()
	require.NoError(t, err)
	require.Empty(t, removed)
}

func TestWrite_currentTooLargeIsNotRead(t *testing.T) {
	t.Parallel()
	root := openRoot(t)
	put(t, root, "big.txt", "123456789")
	spy := &spyTree{root: root}
	w := newWorkspace(t, spy, 8, 100)

	_, err := w.Write(mustPath(t, "big.txt"), sha("123456789"), "x")
	require.ErrorIs(t, err, workspace.ErrTooLarge)
	require.False(t, spy.ops()["ReadFile"], "a file over the limit is never read")

	put(t, root, "grows.txt", "12345678")
	w = newWorkspace(t, &spyTree{root: root, readExtra: []byte("9")}, 8, 100)
	_, err = w.Write(mustPath(t, "grows.txt"), sha("123456789"), "x")
	require.ErrorIs(t, err, workspace.ErrTooLarge)
	require.Equal(t, "12345678", get(t, root, "grows.txt"))
}
