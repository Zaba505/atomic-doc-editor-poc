package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	// ErrNotRegular is a path whose last element is not a regular file, or
	// one of whose elements is a symlink or not a directory (design §4.2).
	ErrNotRegular = errors.New("workspace: not a regular file")

	// ErrTooLarge is a file, or a submitted text once encoded, longer than
	// the Workspace's maxFileBytes (design §4.4 and §4.5).
	ErrTooLarge = errors.New("workspace: file too large")

	// ErrStale is a save whose base is not the hash of the bytes on disk:
	// the file changed after the editor opened it (design §4.5 step 2).
	ErrStale = errors.New("workspace: file changed on disk")

	// ErrReadOnly is a save refused because the file on disk decodes with a
	// ReadOnly reason, such as mixed line endings, so no single line ending
	// can be re-derived for the new bytes.
	ErrReadOnly = errors.New("workspace: file opens read-only")
)

// Tree is the working copy's files, confined to it. *os.Root implements it.
// Every name passed to it is a Path's OS form, or a prefix of one.
type Tree interface {
	Lstat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error)
	Chmod(name string, mode fs.FileMode) error
	Rename(oldname, newname string) error
	Remove(name string) error
	FS() fs.FS
}

var _ Tree = (*os.Root)(nil)

// Entry is one file or directory in the file browser.
type Entry struct {
	Path Path
	Dir  bool
}

// Listing is the file browser's contents. Truncated is set when the walk
// stopped at the Workspace's maxEntries with more entries left to list.
type Listing struct {
	Entries   []Entry
	Truncated bool
}

// Workspace reads, writes and lists the files of one working copy, through
// the Tree it was built with.
type Workspace struct {
	tree         Tree
	maxFileBytes int64
	maxEntries   int
}

// New returns a Workspace over tree. A nil tree, maxFileBytes <= 0 or
// maxEntries <= 0 is an error and a nil Workspace; New never substitutes a
// default.
func New(tree Tree, maxFileBytes int64, maxEntries int) (*Workspace, error) {
	switch {
	case tree == nil:
		return nil, errors.New("workspace: nil tree")
	case maxFileBytes <= 0:
		return nil, fmt.Errorf("workspace: maxFileBytes must be positive, got %d", maxFileBytes)
	case maxEntries <= 0:
		return nil, fmt.Errorf("workspace: maxEntries must be positive, got %d", maxEntries)
	}
	return &Workspace{tree: tree, maxFileBytes: maxFileBytes, maxEntries: maxEntries}, nil
}

// Stat runs the Lstat chain on p and returns its last element's FileInfo. It
// never reads the file.
func (w *Workspace) Stat(p Path) (fs.FileInfo, error) {
	return w.lstatChain(p)
}

// Read returns p's Document (design §4.4). The Lstat chain must pass; a file
// longer than maxFileBytes, by its size or by what was read, is ErrTooLarge;
// bytes that are not text are ErrNotText.
func (w *Workspace) Read(p Path) (Document, error) {
	info, err := w.lstatChain(p)
	if err != nil {
		return Document{}, err
	}
	if info.Size() > w.maxFileBytes {
		return Document{}, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, w.maxFileBytes)
	}
	raw, err := w.tree.ReadFile(p.os)
	if err != nil {
		return Document{}, treeError("read", err)
	}
	if int64(len(raw)) > w.maxFileBytes {
		return Document{}, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, w.maxFileBytes)
	}
	d, err := Decode(raw)
	if err != nil {
		return Document{}, err
	}
	d.Path = p
	return d, nil
}

// Write replaces p's contents with text, following design §4.5:
//
//  1. the Lstat chain;
//  2. the current bytes must hash to base, or ErrStale;
//  3. the current bytes must decode, or ErrNotText, with no ReadOnly reason,
//     or ErrReadOnly; their EOL and BOM are the ones written back;
//  4. text is normalised to LF and encoded with that EOL and BOM;
//  5. more than maxFileBytes encoded bytes is ErrTooLarge, and encoded bytes
//     equal to the current ones return the current Document unwritten;
//  6. the bytes are written to a temp file beside p, which is renamed over p.
//
// A current file over maxFileBytes is ErrTooLarge before it is read, since
// Read never hands out a base for one. A submitted text that does not encode
// to text, such as one holding a NUL byte, is ErrNotText. Every refusal
// writes nothing. On success the returned Document describes the bytes now
// on disk.
//
// Write is not safe to call concurrently for the same file, or alongside
// SweepTemps: both use the same temp name, and one call's removal of a
// leftover temp file can remove another's. The caller serialises them, as
// the editor does under its semaphore (design §4.5).
func (w *Workspace) Write(p Path, base, text string) (Document, error) {
	info, err := w.lstatChain(p)
	if err != nil {
		return Document{}, err
	}
	// Read never opens a file over the limit, so no caller holds a base for
	// one; refusing it here keeps a large file out of memory.
	if info.Size() > w.maxFileBytes {
		return Document{}, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, w.maxFileBytes)
	}
	current, err := w.tree.ReadFile(p.os)
	if err != nil {
		return Document{}, treeError("read", err)
	}
	if int64(len(current)) > w.maxFileBytes {
		return Document{}, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, w.maxFileBytes)
	}
	if sum := sha256.Sum256(current); hex.EncodeToString(sum[:]) != base {
		return Document{}, ErrStale
	}
	cur, err := Decode(current)
	if err != nil {
		return Document{}, err
	}
	if cur.ReadOnly != "" {
		return Document{}, fmt.Errorf("%w: %s", ErrReadOnly, cur.ReadOnly)
	}
	cur.Path = p

	encoded := Encode(NormalizeNewlines(text), cur.EOL, cur.BOM)
	if int64(len(encoded)) > w.maxFileBytes {
		return Document{}, fmt.Errorf("%w: larger than %d bytes", ErrTooLarge, w.maxFileBytes)
	}
	if bytes.Equal(encoded, current) {
		return cur, nil
	}
	next, err := Decode(encoded)
	if err != nil {
		return Document{}, fmt.Errorf("submitted text: %w", err)
	}
	next.Path = p

	if err := w.replace(p.os, encoded, info.Mode().Perm()); err != nil {
		return Document{}, err
	}
	return next, nil
}

// replace writes data to name's temp file and renames it over name. A
// leftover temp file is removed first. If anything fails after the temp file
// is created, it is removed and the first error is returned.
func (w *Workspace) replace(name string, data []byte, perm fs.FileMode) error {
	tmp := tempName(name)
	if err := w.tree.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return treeError("remove leftover temp file", err)
	}
	f, err := w.tree.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return treeError("create temp file", err)
	}
	if err := writeTemp(f, data); err != nil {
		_ = w.tree.Remove(tmp)
		return err
	}
	if err := w.tree.Chmod(tmp, perm); err != nil {
		_ = w.tree.Remove(tmp)
		return treeError("chmod temp file", err)
	}
	if err := w.tree.Rename(tmp, name); err != nil {
		_ = w.tree.Remove(tmp)
		return treeError("rename temp file", err)
	}
	return nil
}

// writeTemp writes every byte of data to f, syncs and closes it. f is closed
// whatever happens, and the first error is returned.
func writeTemp(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return treeError("write temp file", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return treeError("sync temp file", err)
	}
	if err := f.Close(); err != nil {
		return treeError("close temp file", err)
	}
	return nil
}

// tempName is the temp file Write uses for name: "." + its base name +
// ".atomic-doc-editor~", in the same directory.
func tempName(name string) string {
	return filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+tempSuffix)
}

// lstatChain checks design §4.2's regular-files-only rule: every element of p
// but the last must be a directory that is not a symlink, and the last must
// be a regular file. A missing element wraps fs.ErrNotExist; anything else
// wraps ErrNotRegular.
func (w *Workspace) lstatChain(p Path) (fs.FileInfo, error) {
	if p.os == "" {
		return nil, fmt.Errorf("workspace: the zero Path: %w", fs.ErrNotExist)
	}
	sep := string(filepath.Separator)
	elems := strings.Split(p.os, sep)
	for i := 1; i < len(elems); i++ {
		info, err := w.tree.Lstat(strings.Join(elems[:i], sep))
		if err != nil {
			return nil, treeError("lstat", err)
		}
		if !info.Mode().IsDir() {
			return nil, fmt.Errorf("%w: a parent element is a %s", ErrNotRegular, kind(info.Mode()))
		}
	}
	info, err := w.tree.Lstat(p.os)
	if err != nil {
		return nil, treeError("lstat", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: the last element is a %s", ErrNotRegular, kind(info.Mode()))
	}
	return info, nil
}

// kind names a non-regular file mode for an error message.
func kind(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	case mode.IsDir():
		return "directory"
	case mode.IsRegular():
		return "regular file"
	case mode&fs.ModeNamedPipe != 0:
		return "named pipe"
	case mode&fs.ModeDevice != 0:
		return "device"
	case mode&fs.ModeSocket != 0:
		return "socket"
	default:
		return "special file"
	}
}

// List walks the working copy for the file browser (design §4.3). It lists
// directories and regular files that ParsePath accepts, in lexical order,
// never following symlinks. A directory is skipped, with everything under it,
// when ParsePath refuses it, when it cannot be read, or when it is below the
// root and holds an entry named .git or .atomic under strings.EqualFold. At
// most maxEntries entries are listed; Truncated reports that more were left.
// An error reading the root fails List.
func (w *Workspace) List() (Listing, error) {
	var l Listing
	err := w.walk(func(name string, d fs.DirEntry) error {
		p, err := ParsePath(name)
		if err != nil {
			return nil
		}
		dir := d.IsDir()
		if !dir && !d.Type().IsRegular() {
			return nil
		}
		if len(l.Entries) == w.maxEntries {
			l.Truncated = true
			return fs.SkipAll
		}
		l.Entries = append(l.Entries, Entry{Path: p, Dir: dir})
		return nil
	})
	if err != nil {
		return Listing{}, err
	}
	return l, nil
}

// SweepTemps removes every regular file whose name ends in
// ".atomic-doc-editor~", walking with List's directory skipping, and returns
// their paths in walk order. It stops at, and returns, the first Remove
// error, along with the paths removed before it.
func (w *Workspace) SweepTemps() ([]Path, error) {
	var removed []Path
	err := w.walk(func(name string, d fs.DirEntry) error {
		if !d.Type().IsRegular() || !strings.HasSuffix(path.Base(name), tempSuffix) {
			return nil
		}
		local, err := filepath.Localize(name)
		if err != nil {
			return nil
		}
		if err := w.tree.Remove(local); err != nil {
			return treeError("remove temp file", err)
		}
		removed = append(removed, Path{slash: name, os: local})
		return nil
	})
	return removed, err
}

// walk runs fs.WalkDir over the tree's FS and calls visit for every entry
// below the root that is not in a skipped directory. A directory is skipped
// before visit sees it when ParsePath refuses it, when it cannot be read, or
// when it holds an entry named .git or .atomic. visit may return fs.SkipAll.
// An error at the root is returned.
func (w *Workspace) walk(visit func(name string, d fs.DirEntry) error) error {
	fsys := w.tree.FS()
	return fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if name == "." {
			if err != nil {
				return treeError("read the root", err)
			}
			return nil
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return visit(name, d)
		}
		if _, err := ParsePath(name); err != nil {
			return fs.SkipDir
		}
		entries, err := fs.ReadDir(fsys, name)
		if err != nil || holdsRepository(entries) {
			return fs.SkipDir
		}
		return visit(name, d)
	})
}

// holdsRepository reports whether entries hold one named .git or .atomic
// under strings.EqualFold, whatever its type: a nested repository's marker.
func holdsRepository(entries []fs.DirEntry) bool {
	for _, e := range entries {
		if strings.EqualFold(e.Name(), ".git") || strings.EqualFold(e.Name(), ".atomic") {
			return true
		}
	}
	return false
}

// treeError wraps an error from the Tree, dropping the name a *fs.PathError
// or *os.LinkError carries, because design §8.2 keeps paths out of logs.
// errors.Is still finds the underlying cause, such as fs.ErrNotExist.
func treeError(step string, err error) error {
	switch e := err.(type) {
	case *fs.PathError:
		return fmt.Errorf("workspace: %s: %w", step, e.Err)
	case *os.LinkError:
		return fmt.Errorf("workspace: %s: %w", step, e.Err)
	default:
		return fmt.Errorf("workspace: %s: %w", step, err)
	}
}
