package atomiccli

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/z5labs/bedrock"
)

// copiedKeys are passed to atomic with their value verbatim when the parent
// has them set, even to the empty string. Everything not named here, in
// fixedKeys or as HOME is dropped (design section 3.2).
var copiedKeys = [...]string{
	"PATH",
	"ATOMIC_CONFIG_DIR",
	"ATOMIC_LOG",
	"ATOMIC_LOG_DIR",
	"RUST_LOG",
	"TMPDIR",
	"LANG",
	"LC_ALL",
	"XDG_STATE_HOME",
	"HTTPS_PROXY",
	"HTTP_PROXY",
	"ALL_PROXY",
	"NO_PROXY",
	"https_proxy",
	"http_proxy",
	"all_proxy",
	"no_proxy",
}

// fixedKeys are always set to these values, whatever the parent has.
var fixedKeys = [...][2]string{
	{"ATOMIC_NONINTERACTIVE", "1"},
	{"NO_COLOR", "1"},
	{"ATOMIC_SERVICE", "local"},
	{"ATOMIC_DB_LOCK_WAIT_MS", "10000"},
	{"TERM", "dumb"},
}

// ChildEnv builds atomic's whole environment from an allowlist, reading each
// key it knows through env.Value. Nothing else in env reaches the child, so
// an agent identity, a shell-completion hook, CI, EDITOR and the like never
// change what atomic does.
//
// HOME is required and must be absolute. The keys atomic needs to find its
// configuration, logs, locale, temporary directory and proxies are copied
// when set, with their value verbatim, even when it is empty. Five keys are
// always set: ATOMIC_NONINTERACTIVE=1, NO_COLOR=1, ATOMIC_SERVICE=local,
// ATOMIC_DB_LOCK_WAIT_MS=10000 and TERM=dumb.
//
// The result is a list of KEY=value strings sorted by key, each key once.
//
// A [bedrock.ValueNotFoundError] from env.Value means the key is unset. Any
// other error is returned, wrapped, with a nil slice.
func ChildEnv(env bedrock.Environment) ([]string, error) {
	home, ok, err := lookup(env, "HOME")
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, errors.New("atomiccli: child environment: HOME is not set")
	case !filepath.IsAbs(home):
		return nil, fmt.Errorf("atomiccli: child environment: HOME must be an absolute path, got %q", home)
	}

	kvs := make([][2]string, 0, 1+len(copiedKeys)+len(fixedKeys))
	kvs = append(kvs, [2]string{"HOME", home})
	for _, key := range copiedKeys {
		v, ok, err := lookup(env, key)
		if err != nil {
			return nil, err
		}
		if ok {
			kvs = append(kvs, [2]string{key, v})
		}
	}
	kvs = append(kvs, fixedKeys[:]...)

	slices.SortFunc(kvs, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })

	out := make([]string, len(kvs))
	for i, kv := range kvs {
		out[i] = kv[0] + "=" + kv[1]
	}
	return out, nil
}

// lookup reports a key's value and whether it is set. Only a
// [bedrock.ValueNotFoundError] means unset; any other error is returned.
func lookup(env bedrock.Environment, key string) (string, bool, error) {
	v, err := env.Value(key)
	if err == nil {
		return v, true, nil
	}
	var notFound bedrock.ValueNotFoundError
	if errors.As(err, &notFound) {
		return "", false, nil
	}
	return "", false, fmt.Errorf("atomiccli: child environment: read %s: %w", key, err)
}

// LookPath finds the executable name in the directories of pathList, which is
// split with [filepath.SplitList] and walked in order. It never reads the real
// PATH and does no I/O except through stat.
//
// An entry that is not absolute, such as "", "." or "bin", is skipped without
// calling stat. For each absolute directory, stat is called on
// filepath.Join(dir, name), and the first result that is a regular file with
// at least one execute bit is returned. A stat error, a nil FileInfo, a
// directory or a file with no execute bit moves on to the next entry.
//
// When nothing matches, the error wraps [ErrNotFound] and holds pathList
// verbatim. An empty name, a name containing "/", or a nil stat is
// [ErrInvalidCmd], and stat is never called.
func LookPath(pathList, name string, stat func(string) (fs.FileInfo, error)) (string, error) {
	switch {
	case name == "":
		return "", fmt.Errorf("%w: LookPath name must not be empty", ErrInvalidCmd)
	case strings.Contains(name, "/"):
		return "", fmt.Errorf("%w: LookPath name must not contain '/', got %q", ErrInvalidCmd, name)
	case stat == nil:
		return "", fmt.Errorf("%w: LookPath stat must not be nil", ErrInvalidCmd)
	}

	for _, dir := range filepath.SplitList(pathList) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		fi, err := stat(p)
		if err != nil || fi == nil {
			continue
		}
		if fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w (%s): no executable %q", ErrNotFound, pathList, name)
}
