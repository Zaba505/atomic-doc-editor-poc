// Package workspace is the editor's view of the working copy: which paths a
// browser may name, and how a file's bytes become editable text and back.
//
// path.go and codec.go are pure. They import no os package and do no I/O, so
// the rules they hold are table-tested without a disk (design §9).
package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

var (
	// ErrInvalidPath is a path that is not a clean, relative, slash-separated
	// path inside the working copy (design §4.2).
	ErrInvalidPath = errors.New("workspace: invalid path")

	// ErrHidden is a path that names something the editor never shows:
	// Atomic's or Git's own files, the root vault, or the editor's temp files.
	ErrHidden = errors.New("workspace: hidden path")
)

// maxPathBytes is the longest path ParsePath accepts, in bytes.
const maxPathBytes = 4096

// tempSuffix ends the name of every temp file the editor writes (design §4.5).
const tempSuffix = ".atomic-doc-editor~"

// hiddenNames are the elements refused at any depth, compared with
// strings.EqualFold. Atomic ignores these names wherever they appear.
var hiddenNames = [...]string{".atomic", ".git", ".atomic-sandbox", ".atomic-sandbox.d"}

// rootHidden is the element refused only as the first element (D8).
const rootHidden = ".vault"

// Path is a browser-supplied path that passed every rule of design §4.2. Only
// ParsePath makes one; the zero value names nothing.
type Path struct {
	slash string // as the browser sent it, slash-separated
	os    string // filepath.Localize(slash)
}

// ParsePath checks s against design §4.2 and returns it as a Path. It applies
// the rules in this order and returns the first failure:
//
//  1. longer than 4096 bytes: ErrInvalidPath;
//  2. not fs.ValidPath, or ".": ErrInvalidPath;
//  3. an element starting with '-': ErrInvalidPath;
//  4. filepath.Localize fails, as for a NUL byte: ErrInvalidPath;
//  5. an element at any depth equal to .atomic, .git, .atomic-sandbox or
//     .atomic-sandbox.d under strings.EqualFold: ErrHidden;
//  6. a first element equal to .vault under strings.EqualFold: ErrHidden;
//  7. a base name ending in ".atomic-doc-editor~", in any case: ErrHidden.
//
// Every error wraps ErrInvalidPath or ErrHidden and never repeats s, because
// design §8.2 keeps paths out of logs.
func ParsePath(s string) (Path, error) {
	if len(s) > maxPathBytes {
		return Path{}, fmt.Errorf("%w: longer than %d bytes", ErrInvalidPath, maxPathBytes)
	}
	if !fs.ValidPath(s) || s == "." {
		return Path{}, fmt.Errorf("%w: not a clean relative slash-separated path", ErrInvalidPath)
	}
	elems := strings.Split(s, "/")
	for _, e := range elems {
		if strings.HasPrefix(e, "-") {
			return Path{}, fmt.Errorf("%w: an element starts with a dash", ErrInvalidPath)
		}
	}
	local, err := filepath.Localize(s)
	if err != nil {
		return Path{}, fmt.Errorf("%w: not representable on this system", ErrInvalidPath)
	}
	for _, e := range elems {
		for _, h := range hiddenNames {
			if strings.EqualFold(e, h) {
				return Path{}, fmt.Errorf("%w: an element is reserved by atomic or git", ErrHidden)
			}
		}
	}
	if strings.EqualFold(elems[0], rootHidden) {
		return Path{}, fmt.Errorf("%w: the root vault is managed by atomic", ErrHidden)
	}
	if hasSuffixFold(path.Base(s), tempSuffix) {
		return Path{}, fmt.Errorf("%w: an editor temp file", ErrHidden)
	}
	return Path{slash: s, os: local}, nil
}

// String returns the path exactly as it was given to ParsePath.
func (p Path) String() string { return p.slash }

// hasSuffixFold reports whether s ends in suffix under strings.EqualFold.
// suffix is ASCII, so comparing the last len(suffix) bytes is exact.
func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}
