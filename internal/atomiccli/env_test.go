package atomiccli_test

import (
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

var fixedEnv = []string{
	"ATOMIC_DB_LOCK_WAIT_MS=10000",
	"ATOMIC_NONINTERACTIVE=1",
	"ATOMIC_SERVICE=local",
	"NO_COLOR=1",
	"TERM=dumb",
}

var copiedKeys = []string{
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

var droppedKeys = []string{
	"ATOMIC_AGENT_IDENTITY",
	"ATOMIC_DELEGATION",
	"ATOMIC_AI_MODEL",
	"ATOMIC_AI_PROVIDER",
	"ATOMIC_SESSION_ID",
	"ATOMIC_RPC",
	"ATOMIC_DAEMON_SOCKET",
	"ATOMIC_DAEMON_MODE",
	"XDG_RUNTIME_DIR",
	"COMPLETE",
	"CI",
	"EDITOR",
	"VISUAL",
	"SHELL",
	"SSH_AUTH_SOCK",
}

// withFixed is the five fixed keys plus extra, sorted the way ChildEnv sorts:
// by key, not by the whole KEY=value string.
func withFixed(extra ...string) []string {
	out := append(slices.Clone(fixedEnv), extra...)
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(key(a), key(b)) })
	return out
}

func key(kv string) string {
	k, _, _ := strings.Cut(kv, "=")
	return k
}

// errEnv fails with err for key, has HOME=/home/u, and has nothing else set.
type errEnv struct {
	err error
	key string
}

func (e errEnv) Value(name string) (string, error) {
	switch name {
	case e.key:
		return "", e.err
	case "HOME":
		return "/home/u", nil
	}
	return "", bedrock.ValueNotFoundError{Name: name}
}

func TestChildEnv(t *testing.T) {
	t.Parallel()

	allCopied := map[string]string{"HOME": "/home/u"}
	wantAllCopied := []string{"HOME=/home/u"}
	for _, k := range copiedKeys {
		allCopied[k] = "v-" + k
		wantAllCopied = append(wantAllCopied, k+"=v-"+k)
	}

	allDropped := map[string]string{"HOME": "/home/u"}
	for _, k := range droppedKeys {
		allDropped[k] = "x"
	}

	tests := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{
			name: "only HOME",
			env:  map[string]string{"HOME": "/home/u"},
			want: []string{
				"ATOMIC_DB_LOCK_WAIT_MS=10000",
				"ATOMIC_NONINTERACTIVE=1",
				"ATOMIC_SERVICE=local",
				"HOME=/home/u",
				"NO_COLOR=1",
				"TERM=dumb",
			},
		},
		{
			name: "every copied key",
			env:  allCopied,
			want: withFixed(wantAllCopied...),
		},
		{
			name: "fixed keys override the parent",
			env: map[string]string{
				"HOME":                   "/home/u",
				"NO_COLOR":               "0",
				"TERM":                   "xterm-256color",
				"ATOMIC_SERVICE":         "daemon",
				"ATOMIC_NONINTERACTIVE":  "0",
				"ATOMIC_DB_LOCK_WAIT_MS": "1",
			},
			want: withFixed("HOME=/home/u"),
		},
		{
			name: "dropped keys never appear",
			env:  allDropped,
			want: withFixed("HOME=/home/u"),
		},
		{
			name: "empty value is copied",
			env:  map[string]string{"HOME": "/home/u", "LANG": ""},
			want: withFixed("HOME=/home/u", "LANG="),
		},
		{
			name: "copied keys interleave with the fixed keys",
			env:  map[string]string{"HOME": "/home/u", "NO_PROXY": "a", "NO_COLOR": "0"},
			want: []string{
				"ATOMIC_DB_LOCK_WAIT_MS=10000",
				"ATOMIC_NONINTERACTIVE=1",
				"ATOMIC_SERVICE=local",
				"HOME=/home/u",
				"NO_COLOR=1",
				"NO_PROXY=a",
				"TERM=dumb",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bedrock.NewStaticEnvironment(tc.env)

			got, err := atomiccli.ChildEnv(env)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)

			again, err := atomiccli.ChildEnv(env)
			require.NoError(t, err)
			require.Equal(t, got, again)
		})
	}
}

func TestChildEnvKeysAppearOnce(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HOME": "/home/u"}
	for _, k := range slices.Concat(copiedKeys, droppedKeys) {
		env[k] = "v"
	}
	maps.Copy(env, map[string]string{"NO_COLOR": "0", "TERM": "xterm", "ATOMIC_SERVICE": "daemon"})

	got, err := atomiccli.ChildEnv(bedrock.NewStaticEnvironment(env))
	require.NoError(t, err)

	seen := map[string]int{}
	for _, kv := range got {
		k, _, ok := strings.Cut(kv, "=")
		require.True(t, ok, kv)
		seen[k]++
	}
	for k, n := range seen {
		require.Equal(t, 1, n, k)
	}
	require.Len(t, seen, 1+len(copiedKeys)+len(fixedEnv))
}

func TestChildEnvHome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "unset", env: map[string]string{"PATH": "/usr/bin"}},
		{name: "empty", env: map[string]string{"HOME": ""}},
		{name: "relative", env: map[string]string{"HOME": "home/u"}},
		{name: "tilde", env: map[string]string{"HOME": "~"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := atomiccli.ChildEnv(bedrock.NewStaticEnvironment(tc.env))
			require.ErrorContains(t, err, "HOME")
			require.Nil(t, got)
		})
	}
}

func TestChildEnvValueError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, key := range []string{"HOME", "PATH", "no_proxy"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			got, err := atomiccli.ChildEnv(errEnv{err: boom, key: key})
			require.ErrorIs(t, err, boom)
			require.ErrorContains(t, err, key)
			require.Nil(t, got)
		})
	}
}

type fakeInfo struct {
	mode fs.FileMode
}

func (fi fakeInfo) Name() string       { return "atomic" }
func (fi fakeInfo) Size() int64        { return 0 }
func (fi fakeInfo) Mode() fs.FileMode  { return fi.mode }
func (fi fakeInfo) ModTime() time.Time { return time.Time{} }
func (fi fakeInfo) IsDir() bool        { return fi.mode.IsDir() }
func (fi fakeInfo) Sys() any           { return nil }

// fakeStat is a map-backed stat. A path in errs returns that error, a path in
// nilInfo returns (nil, nil), a path in modes returns a FileInfo with that
// mode, and any other path is fs.ErrNotExist.
type fakeStat struct {
	modes   map[string]fs.FileMode
	errs    map[string]error
	nilInfo map[string]bool
	asked   []string
}

func (f *fakeStat) stat(name string) (fs.FileInfo, error) {
	f.asked = append(f.asked, name)
	if err, ok := f.errs[name]; ok {
		return nil, err
	}
	if f.nilInfo[name] {
		return nil, nil
	}
	if m, ok := f.modes[name]; ok {
		return fakeInfo{mode: m}, nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

func TestLookPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		pathList  string
		modes     map[string]fs.FileMode
		errs      map[string]error
		nilInfo   map[string]bool
		want      string
		wantAsked []string
	}{
		{
			name:      "match in the second directory",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/b/atomic": 0o755},
			want:      "/b/atomic",
			wantAsked: []string{"/a/atomic", "/b/atomic"},
		},
		{
			name:      "first of two matches wins",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/a/atomic": 0o755, "/b/atomic": 0o755},
			want:      "/a/atomic",
			wantAsked: []string{"/a/atomic"},
		},
		{
			name:      "non-executable file is skipped",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/a/atomic": 0o644, "/b/atomic": 0o755},
			want:      "/b/atomic",
			wantAsked: []string{"/a/atomic", "/b/atomic"},
		},
		{
			name:      "directory is skipped",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/a/atomic": fs.ModeDir | 0o755, "/b/atomic": 0o755},
			want:      "/b/atomic",
			wantAsked: []string{"/a/atomic", "/b/atomic"},
		},
		{
			name:      "owner execute bit",
			pathList:  "/a",
			modes:     map[string]fs.FileMode{"/a/atomic": 0o100},
			want:      "/a/atomic",
			wantAsked: []string{"/a/atomic"},
		},
		{
			name:      "group execute bit",
			pathList:  "/a",
			modes:     map[string]fs.FileMode{"/a/atomic": 0o010},
			want:      "/a/atomic",
			wantAsked: []string{"/a/atomic"},
		},
		{
			name:      "other execute bit",
			pathList:  "/a",
			modes:     map[string]fs.FileMode{"/a/atomic": 0o001},
			want:      "/a/atomic",
			wantAsked: []string{"/a/atomic"},
		},
		{
			name:      "empty entry is never stat'd",
			pathList:  ":/usr/bin",
			modes:     map[string]fs.FileMode{"/usr/bin/atomic": 0o755, "atomic": 0o755},
			want:      "/usr/bin/atomic",
			wantAsked: []string{"/usr/bin/atomic"},
		},
		{
			name:      "relative entry is never stat'd",
			pathList:  "bin:/usr/bin",
			modes:     map[string]fs.FileMode{"/usr/bin/atomic": 0o755, "bin/atomic": 0o755},
			want:      "/usr/bin/atomic",
			wantAsked: []string{"/usr/bin/atomic"},
		},
		{
			name:      "dot entry is never stat'd",
			pathList:  ".:/usr/bin",
			modes:     map[string]fs.FileMode{"/usr/bin/atomic": 0o755, "atomic": 0o755},
			want:      "/usr/bin/atomic",
			wantAsked: []string{"/usr/bin/atomic"},
		},
		{
			name:      "stat error other than not-exist is skipped",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/b/atomic": 0o755},
			errs:      map[string]error{"/a/atomic": fs.ErrPermission},
			want:      "/b/atomic",
			wantAsked: []string{"/a/atomic", "/b/atomic"},
		},
		{
			name:      "nil FileInfo without an error is skipped",
			pathList:  "/a:/b",
			modes:     map[string]fs.FileMode{"/b/atomic": 0o755},
			nilInfo:   map[string]bool{"/a/atomic": true},
			want:      "/b/atomic",
			wantAsked: []string{"/a/atomic", "/b/atomic"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeStat{modes: tc.modes, errs: tc.errs, nilInfo: tc.nilInfo}
			got, err := atomiccli.LookPath(tc.pathList, "atomic", f.stat)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.wantAsked, f.asked)
		})
	}
}

func TestLookPathNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		pathList  string
		wantAsked []string
	}{
		{name: "nothing matches", pathList: "/a:/b", wantAsked: []string{"/a/atomic", "/b/atomic"}},
		{name: "only relative entries", pathList: ".:bin:", wantAsked: nil},
		{name: "empty pathList", pathList: "", wantAsked: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeStat{modes: map[string]fs.FileMode{"/a/atomic": 0o644, "/b/atomic": fs.ModeDir | 0o755}}
			got, err := atomiccli.LookPath(tc.pathList, "atomic", f.stat)
			require.ErrorIs(t, err, atomiccli.ErrNotFound)
			require.Contains(t, err.Error(), "("+tc.pathList+")")
			require.Empty(t, got)
			require.Equal(t, tc.wantAsked, f.asked)
		})
	}
}

func TestLookPathInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		bin     string
		nilStat bool
	}{
		{name: "empty name", bin: ""},
		{name: "name with slash", bin: "bin/atomic"},
		{name: "absolute name", bin: "/usr/bin/atomic"},
		{name: "nil stat", bin: "atomic", nilStat: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeStat{modes: map[string]fs.FileMode{"/usr/bin/atomic": 0o755}}
			stat := f.stat
			if tc.nilStat {
				stat = nil
			}
			got, err := atomiccli.LookPath("/usr/bin", tc.bin, stat)
			require.ErrorIs(t, err, atomiccli.ErrInvalidCmd)
			require.Empty(t, got)
			require.Empty(t, f.asked)
		})
	}
}
