package app_test

import (
	"errors"
	"maps"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock"
	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/bedrock/host/hosttest"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/app"
)

const projectURL = "https://acme.atomic.storage/workspaces/w/projects/p"

// socket is DOCEDIT_ATOMICD_SOCKET in the fixture's environment.
const socket = "/run/atomicd/atomicd.sock"

// fixture is a hosttest directory, and the smallest environment that reads
// cleanly against it.
type fixture struct {
	host  *hosttest.Host
	files *hosttest.Filesystem
	env   map[string]string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	h := hosttest.New(t)
	return fixture{
		host:  h,
		files: h.Filesystem(),
		env: map[string]string{
			"DOCEDIT_PROJECT_URL":    projectURL,
			"DOCEDIT_WORKDIR":        h.Path("wc"),
			"DOCEDIT_ATOMICD_SOCKET": socket,
		},
	}
}

// read reads the settings from the fixture's environment with set applied
// on top and the unset names removed.
func (f fixture) read(t *testing.T, set map[string]string, unset ...string) (app.Settings, error) {
	t.Helper()
	return f.readWith(t, f.files, set, unset...)
}

func (f fixture) readWith(t *testing.T, files app.Files, set map[string]string, unset ...string) (app.Settings, error) {
	t.Helper()
	env := maps.Clone(f.env)
	maps.Copy(env, set)
	for _, name := range unset {
		delete(env, name)
	}
	return app.ReadSettings(t.Context(), bedrock.NewStaticEnvironment(env), files)
}

// configNames collects the Name of every *config.Error in err's tree,
// walking both Unwrap() error and Unwrap() []error.
func configNames(err error) []string {
	var names []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if ce, ok := e.(*config.Error); ok {
			names = append(names, ce.Name)
		}
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return names
}

func requireNames(t *testing.T, err error, want ...string) {
	t.Helper()
	require.Error(t, err)
	require.ElementsMatch(t, want, configNames(err), "error: %v", err)
}

// failingGetwd is a Files whose Getwd fails.
type failingGetwd struct{}

func (failingGetwd) Getwd() (string, error) { return "", errors.New("getwd failed") }

func TestReadSettingsDefaults(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	s, err := f.read(t, nil)
	require.NoError(t, err)

	require.Equal(t, projectURL+"/code", s.Project.String())
	require.Equal(t, f.host.Path("wc"), s.WorkDir)
	require.Equal(t, socket, s.Socket)
	require.Equal(t, "127.0.0.1:8443", s.HTTP.Addr)
	require.Equal(t, "8443", s.Port)
	require.Equal(t, "127.0.0.1:8443", s.LinkAddr)
	require.Equal(t, int64(1048576), s.MaxFileBytes)
	require.Equal(t, 60*time.Second, s.RPCTimeout)
	require.Equal(t, 5*time.Minute, s.PushTimeout)
	require.Equal(t, 60*time.Second, s.RequestTimeout)
	require.Equal(t, 2*time.Second, s.HTTP.ReadHeaderTimeout)
	require.Equal(t, 30*time.Second, s.HTTP.ReadTimeout)
	require.Equal(t, 6*time.Minute, s.HTTP.WriteTimeout)
	require.Equal(t, 120*time.Second, s.HTTP.IdleTimeout)
	require.Equal(t, 1<<20, s.HTTP.MaxHeaderBytes)
	require.Equal(t, []string{"localhost", "127.0.0.1"}, s.CertHosts)

	// HTTP is httpserver's defaults with Addr and the five limits applied.
	want := httpserver.DefaultSettings()
	want.Addr = "127.0.0.1:8443"
	want.ReadTimeout = 30 * time.Second
	want.WriteTimeout = 6 * time.Minute
	require.Equal(t, want, s.HTTP)
	require.Nil(t, s.HTTP.TLS)
}

func TestReadSettingsReportsEveryProblem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	_, err := f.read(t, map[string]string{
		"DOCEDIT_WORKDIR":                "",
		"DOCEDIT_ATOMICD_SOCKET":         "run/atomicd.sock",
		"DOCEDIT_ADDR":                   "127.0.0.1:0",
		"DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "maybe",
		"DOCEDIT_MAX_FILE_BYTES":         "1023",
		"DOCEDIT_RPC_TIMEOUT":            "0s",
		"DOCEDIT_REQUEST_TIMEOUT":        "1500ms",
	}, "DOCEDIT_PROJECT_URL")

	requireNames(t, err,
		"DOCEDIT_PROJECT_URL",
		"DOCEDIT_WORKDIR",
		"DOCEDIT_ATOMICD_SOCKET",
		"DOCEDIT_ADDR",
		"DOCEDIT_ALLOW_UNSPECIFIED_ADDR",
		"DOCEDIT_MAX_FILE_BYTES",
		"DOCEDIT_RPC_TIMEOUT",
		"DOCEDIT_REQUEST_TIMEOUT",
	)
	// One "config NAME: ..." line each.
	lines := strings.Split(err.Error(), "\n")
	require.Len(t, lines, 8)
	for _, line := range lines {
		require.True(t, strings.HasPrefix(line, "config DOCEDIT_"), "line %q", line)
	}
}

func TestReadSettingsWorkDir(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	wd, err := f.files.Getwd()
	require.NoError(t, err)

	t.Run("absolute stays as given, without Getwd", func(t *testing.T) {
		t.Parallel()
		s, err := f.readWith(t, failingGetwd{}, map[string]string{"DOCEDIT_WORKDIR": "/srv/x"})
		require.NoError(t, err)
		require.Equal(t, "/srv/x", s.WorkDir)
	})

	for _, tc := range []struct{ in, want string }{
		{"wc", filepath.Join(wd, "wc")},
		{"../wc", filepath.Clean(wd + "/../wc")},
		{"/srv/../x", "/x"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			s, err := f.read(t, map[string]string{"DOCEDIT_WORKDIR": tc.in})
			require.NoError(t, err)
			require.Equal(t, tc.want, s.WorkDir)
		})
	}

	t.Run("relative with a failing Getwd", func(t *testing.T) {
		t.Parallel()
		_, err := f.readWith(t, failingGetwd{}, map[string]string{"DOCEDIT_WORKDIR": "wc"})
		requireNames(t, err, "DOCEDIT_WORKDIR")
	})

	t.Run("unset", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, nil, "DOCEDIT_WORKDIR")
		requireNames(t, err, "DOCEDIT_WORKDIR")
	})
}

// checkOne reads the fixture with name set to each value, and requires
// that the good values read cleanly and the bad ones fail under name alone.
func checkOne(t *testing.T, f fixture, name string, good, bad []string) {
	t.Helper()
	for _, v := range good {
		t.Run("good "+v, func(t *testing.T) {
			t.Parallel()
			_, err := f.read(t, map[string]string{name: v})
			require.NoError(t, err)
		})
	}
	for _, v := range bad {
		t.Run("bad "+v, func(t *testing.T) {
			t.Parallel()
			_, err := f.read(t, map[string]string{name: v})
			requireNames(t, err, name)
		})
	}
}

func TestReadSettingsOneAtATime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	t.Run("ADDR", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_ADDR",
			[]string{"localhost:8443", "[::1]:8443", "127.0.0.2:8443"},
			[]string{"0.0.0.0:8443", ":8443", "192.168.1.2:8443", "example.com:8443", "127.0.0.1:0", "127.0.0.1", "[::1%lo]:8443"},
		)
	})
	t.Run("MAX_FILE_BYTES", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_MAX_FILE_BYTES",
			[]string{"1024", "10485760"},
			[]string{"1023", "10485761", "abc"},
		)
	})
	t.Run("REQUEST_TIMEOUT", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_REQUEST_TIMEOUT",
			[]string{"1s", "2m"},
			[]string{"0s", "500ms", "1500ms"},
		)
	})
	t.Run("ATOMICD_SOCKET", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_ATOMICD_SOCKET",
			[]string{"/run/atomicd/atomicd.sock", "/tmp/a.sock"},
			[]string{"", "atomicd.sock", "./run/atomicd.sock"},
		)
		t.Run("unset", func(t *testing.T) {
			t.Parallel()
			_, err := f.read(t, nil, "DOCEDIT_ATOMICD_SOCKET")
			requireNames(t, err, "DOCEDIT_ATOMICD_SOCKET")
		})
	})
	t.Run("ALLOW_UNSPECIFIED_ADDR", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR",
			[]string{"true", "false", "1", "0"},
			[]string{"", "yes", "on", "maybe"},
		)
	})
	t.Run("PROJECT_URL", func(t *testing.T) {
		t.Parallel()
		checkOne(t, f, "DOCEDIT_PROJECT_URL",
			nil,
			[]string{"http://acme.atomic.storage/workspaces/w/projects/p", "https://u:pw@acme.atomic.storage/workspaces/w/projects/p"},
		)
	})
	t.Run("timeouts", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"DOCEDIT_RPC_TIMEOUT", "DOCEDIT_PUSH_TIMEOUT"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				checkOne(t, f, name, []string{"1ns", "1h"}, []string{"0s", "-1s", "abc"})
			})
		}
	})
	t.Run("server limits", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"DOCEDIT_READ_HEADER_TIMEOUT", "DOCEDIT_READ_TIMEOUT", "DOCEDIT_IDLE_TIMEOUT"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				checkOne(t, f, name, []string{"0s", "1m"}, []string{"-1s", "abc"})
			})
		}
		t.Run("DOCEDIT_MAX_HEADER_BYTES", func(t *testing.T) {
			t.Parallel()
			checkOne(t, f, "DOCEDIT_MAX_HEADER_BYTES", []string{"1", "4096"}, []string{"0", "-1", "abc"})
		})
	})

	t.Run("PROJECT_URL error shows the expected shape", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PROJECT_URL": "https://acme.atomic.storage/not-a-project"})
		requireNames(t, err, "DOCEDIT_PROJECT_URL")
		require.Contains(t, err.Error(), "config DOCEDIT_PROJECT_URL: ")
		require.Contains(t, err.Error(), "/workspaces/")
		require.Contains(t, err.Error(), "/projects/")
	})

	t.Run("set values are used", func(t *testing.T) {
		t.Parallel()
		s, err := f.read(t, map[string]string{
			"DOCEDIT_ATOMICD_SOCKET":      "/srv/atomicd.sock",
			"DOCEDIT_ADDR":                "localhost:9000",
			"DOCEDIT_MAX_FILE_BYTES":      "2048",
			"DOCEDIT_RPC_TIMEOUT":         "10s",
			"DOCEDIT_REQUEST_TIMEOUT":     "2m",
			"DOCEDIT_READ_HEADER_TIMEOUT": "3s",
			"DOCEDIT_READ_TIMEOUT":        "4s",
			"DOCEDIT_WRITE_TIMEOUT":       "10m",
			"DOCEDIT_IDLE_TIMEOUT":        "5s",
			"DOCEDIT_MAX_HEADER_BYTES":    "4096",
		})
		require.NoError(t, err)
		require.Equal(t, "/srv/atomicd.sock", s.Socket)
		require.Equal(t, "localhost:9000", s.HTTP.Addr)
		require.Equal(t, "9000", s.Port)
		require.Equal(t, "localhost:9000", s.LinkAddr)
		require.Equal(t, int64(2048), s.MaxFileBytes)
		require.Equal(t, 10*time.Second, s.RPCTimeout)
		require.Equal(t, 2*time.Minute, s.RequestTimeout)
		require.Equal(t, 3*time.Second, s.HTTP.ReadHeaderTimeout)
		require.Equal(t, 4*time.Second, s.HTTP.ReadTimeout)
		require.Equal(t, 10*time.Minute, s.HTTP.WriteTimeout)
		require.Equal(t, 5*time.Second, s.HTTP.IdleTimeout)
		require.Equal(t, 4096, s.HTTP.MaxHeaderBytes)
	})
}

func TestReadSettingsWriteTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	t.Run("default follows the push timeout", func(t *testing.T) {
		t.Parallel()
		s, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "10m"})
		require.NoError(t, err)
		require.Equal(t, 10*time.Minute, s.PushTimeout)
		require.Equal(t, 11*time.Minute, s.HTTP.WriteTimeout)
	})
	t.Run("not longer than the push timeout", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "5m", "DOCEDIT_WRITE_TIMEOUT": "5m"})
		requireNames(t, err, "DOCEDIT_WRITE_TIMEOUT")
	})
	t.Run("malformed push timeout names only itself", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "abc"})
		requireNames(t, err, "DOCEDIT_PUSH_TIMEOUT")
	})
	t.Run("a push timeout too long to derive from names only itself", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "2562047h47m"})
		requireNames(t, err, "DOCEDIT_PUSH_TIMEOUT")
	})
	t.Run("the longest push timeout derives a write timeout", func(t *testing.T) {
		t.Parallel()
		push := time.Duration(math.MaxInt64) - time.Minute
		s, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": push.String()})
		require.NoError(t, err)
		require.Equal(t, time.Duration(math.MaxInt64), s.HTTP.WriteTimeout)
	})
	t.Run("both malformed are both named", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "abc", "DOCEDIT_WRITE_TIMEOUT": "-1s"})
		requireNames(t, err, "DOCEDIT_PUSH_TIMEOUT", "DOCEDIT_WRITE_TIMEOUT")
	})
	t.Run("malformed push timeout skips the comparison", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_PUSH_TIMEOUT": "0s", "DOCEDIT_WRITE_TIMEOUT": "1s"})
		requireNames(t, err, "DOCEDIT_PUSH_TIMEOUT")
	})
}

// TestReadSettingsRemoved is sidecar design §6: the settings only the CLI
// needed are no longer read, so setting one, even to a value that used to
// be refused, has no effect and causes no error.
func TestReadSettingsRemoved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	want, err := f.read(t, nil)
	require.NoError(t, err)

	got, err := f.read(t, map[string]string{
		"DOCEDIT_ATOMIC":        "not/absolute",
		"DOCEDIT_IDENTITY":      "-x",
		"DOCEDIT_VIEW":          "a b",
		"DOCEDIT_CLONE_TIMEOUT": "abc",
		"DOCEDIT_CLI_TIMEOUT":   "-1s",
	})
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// TestReadSettingsUnspecifiedAddr is SD14: DOCEDIT_ALLOW_UNSPECIFIED_ADDR
// lets DOCEDIT_ADDR's host be 0.0.0.0 or ::, and nothing else.
func TestReadSettingsUnspecifiedAddr(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	for _, addr := range []string{"0.0.0.0:8443", "[::]:8443"} {
		t.Run("allowed "+addr, func(t *testing.T) {
			t.Parallel()
			s, err := f.read(t, map[string]string{"DOCEDIT_ADDR": addr, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "true"})
			require.NoError(t, err)
			require.Equal(t, addr, s.HTTP.Addr)
			require.Equal(t, "8443", s.Port)
			require.Equal(t, "127.0.0.1:8443", s.LinkAddr)
			require.Equal(t, []string{"localhost", "127.0.0.1"}, s.CertHosts)
		})
		for _, allow := range []string{"", "false", "0"} {
			t.Run("refused "+addr+" with "+allow, func(t *testing.T) {
				t.Parallel()
				set := map[string]string{"DOCEDIT_ADDR": addr}
				if allow != "" {
					set["DOCEDIT_ALLOW_UNSPECIFIED_ADDR"] = allow
				}
				_, err := f.read(t, set)
				requireNames(t, err, "DOCEDIT_ADDR")
				require.Contains(t, err.Error(), "DOCEDIT_ALLOW_UNSPECIFIED_ADDR")
			})
		}
	}

	t.Run("still refused when allowed", func(t *testing.T) {
		t.Parallel()
		for _, addr := range []string{":8443", "192.168.1.2:8443", "example.com:8443", "0.0.0.0:0", "[::]:0", "[::%lo]:8443"} {
			_, err := f.read(t, map[string]string{"DOCEDIT_ADDR": addr, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "true"})
			requireNames(t, err, "DOCEDIT_ADDR")
		}
	})

	t.Run("loopback is unchanged when allowed", func(t *testing.T) {
		t.Parallel()
		for addr, link := range map[string]string{
			"127.0.0.1:8443": "127.0.0.1:8443",
			"localhost:8443": "localhost:8443",
			"[::1]:8443":     "[::1]:8443",
		} {
			s, err := f.read(t, map[string]string{"DOCEDIT_ADDR": addr, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "true"})
			require.NoError(t, err)
			require.Equal(t, link, s.LinkAddr)
		}
	})

	t.Run("a malformed allow names only itself", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_ADDR": "0.0.0.0:8443", "DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "maybe"})
		requireNames(t, err, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR")
	})

	t.Run("a malformed allow beside a non-loopback addr names both", func(t *testing.T) {
		t.Parallel()
		_, err := f.read(t, map[string]string{"DOCEDIT_ADDR": "192.168.1.2:8443", "DOCEDIT_ALLOW_UNSPECIFIED_ADDR": "maybe"})
		requireNames(t, err, "DOCEDIT_ADDR", "DOCEDIT_ALLOW_UNSPECIFIED_ADDR")
	})
}

func TestReadSettingsCertHosts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	for _, tc := range []struct {
		addr string
		want []string
	}{
		{"127.0.0.1:8443", []string{"localhost", "127.0.0.1"}},
		{"localhost:8443", []string{"localhost", "127.0.0.1"}},
		{"[::1]:8443", []string{"localhost", "127.0.0.1", "::1"}},
		{"[0:0:0:0:0:0:0:1]:8443", []string{"localhost", "127.0.0.1", "::1"}},
		{"127.0.0.2:8443", []string{"localhost", "127.0.0.1", "127.0.0.2"}},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			t.Parallel()
			s, err := f.read(t, map[string]string{"DOCEDIT_ADDR": tc.addr})
			require.NoError(t, err)
			require.Equal(t, tc.want, s.CertHosts)
			require.Equal(t, "8443", s.Port)
			require.Equal(t, tc.addr, s.HTTP.Addr)
			require.Equal(t, tc.addr, s.LinkAddr)
		})
	}
}
