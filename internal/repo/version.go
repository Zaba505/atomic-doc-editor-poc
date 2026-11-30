package repo

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

const opVersion = "version"

// versionLine is the first line of `--version` (design §3.3).
var versionLine = regexp.MustCompile(`^atomic (\d+)\.(\d+)\.(\d+)`)

// Version is an atomic release, as `atomic --version` names it.
type Version struct{ Major, Minor, Patch int }

// Tested reports whether v is a release this editor was tested against:
// exactly the 0.22.x series.
func (v Version) Tested() bool {
	return v.Major == 0 && v.Minor == 22
}

// ReadVersion runs `--no-color --version` in dir, which must be absolute, and
// parses the first line of stdout. Init passes HOME as dir, since no working
// copy need exist yet.
//
// A first line that does not start "atomic X.Y.Z" is ErrSchema. A runner
// error or non-zero exit is an [*Error] with Op "version".
func ReadVersion(ctx context.Context, r Runner, dir string) (Version, error) {
	switch {
	case r == nil:
		return Version{}, errors.New("repo: version: runner is nil")
	case !filepath.IsAbs(dir):
		return Version{}, errors.New("repo: version: dir must be an absolute path")
	}
	res, err := r.Run(ctx, dir, atomiccli.Command{Flags: []string{"--version"}})
	if err != nil {
		return Version{}, classify(opVersion, res, err)
	}
	first, _, _ := bytes.Cut(res.Stdout, []byte("\n"))
	m := versionLine.FindSubmatch(first)
	if m == nil {
		return Version{}, schemaError(opVersion, reasonVersionShape)
	}
	var parts [3]int
	for i := range parts {
		n, err := strconv.Atoi(string(m[i+1]))
		if err != nil {
			return Version{}, schemaError(opVersion, reasonVersionShape)
		}
		parts[i] = n
	}
	return Version{Major: parts[0], Minor: parts[1], Patch: parts[2]}, nil
}
