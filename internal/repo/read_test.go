package repo_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

const (
	testBin  = "/opt/atomic/bin/atomic"
	testHome = "/home/test"
	testDir  = "/work/docs"
)

// The argv of each read, after the program name, as atomiccli.Client builds it.
var (
	statusArgv   = []string{"--no-color", "status", "--json"}
	viewListArgv = []string{"--no-color", "view", "list", "--json"}
	whoamiArgv   = []string{"--no-color", "identity", "whoami", "--format=json"}
	remoteArgv   = []string{"--no-color", "remote", "--verbose"}
	versionArgv  = []string{"--no-color", "--version"}
)

func logArgv(path string) []string {
	return []string{"--no-color", "log", "--format=json", "--all", "--path=" + path}
}

func showArgv(name string) []string {
	return []string{"--no-color", "identity", "show", "--format=json", "--", name}
}

// newClient puts script behind a real atomiccli.Client.
func newClient(t *testing.T, script *atomicclitest.Script) *atomiccli.Client {
	t.Helper()
	c, err := atomiccli.NewClient(script, testBin, []string{"HOME=" + testHome})
	require.NoError(t, err)
	return c
}

// newRepo opens testDir behind a Script that expects exactly steps.
func newRepo(t *testing.T, steps ...atomicclitest.Step) (*repo.Repo, *atomicclitest.Script) {
	t.Helper()
	script := atomicclitest.New(steps...)
	r, err := repo.Open(newClient(t, script), testDir)
	require.NoError(t, err)
	return r, script
}

// sampleStep answers argv with a golden sample, after checking that the
// sample was captured with that argv.
func sampleStep(t *testing.T, name string, argv []string) atomicclitest.Step {
	t.Helper()
	require.Equal(t, argv, loadGoldenIndex(t).Samples[name].Args, "sample %s was captured with another argv", name)
	return atomicclitest.Step{Args: argv, Result: golden(t, name)}
}

// stdoutStep answers argv with stdout and exit 0.
func stdoutStep(argv []string, stdout string) atomicclitest.Step {
	return atomicclitest.Step{Args: argv, Result: atomiccli.Result{Stdout: []byte(stdout)}}
}

// requireOneCall checks that script ran exactly one command, with argv in dir,
// and used every step.
func requireOneCall(t *testing.T, script *atomicclitest.Script, argv []string, dir string) {
	t.Helper()
	require.NoError(t, script.Done())
	calls := script.Calls()
	require.Len(t, calls, 1)
	require.Equal(t, testBin, calls[0].Path)
	require.Equal(t, dir, calls[0].Dir)
	require.Equal(t, argv, calls[0].Args)
	require.Equal(t, []string{"HOME=" + testHome}, calls[0].Env)
}

// operands returns what follows "--" in argv.
func operands(argv []string) []string {
	if i := slices.Index(argv, "--"); i >= 0 {
		return argv[i+1:]
	}
	return nil
}

func TestOpen(t *testing.T) {
	t.Parallel()
	c := newClient(t, atomicclitest.New())

	t.Run("accepts an absolute clean dir", func(t *testing.T) {
		t.Parallel()
		r, err := repo.Open(c, testDir)
		require.NoError(t, err)
		require.NotNil(t, r)
	})

	cases := []struct {
		name   string
		runner repo.Runner
		dir    string
	}{
		{"nil runner", nil, testDir},
		{"relative dir", c, "relative/dir"},
		{"empty dir", c, ""},
		{"unclean dir", c, "/a/../b"},
		{"trailing slash", c, "/work/docs/"},
		{"doubled slash", c, "/work//docs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := repo.Open(tc.runner, tc.dir)
			require.Error(t, err)
			require.Nil(t, r)
			if tc.dir != "" {
				require.NotContains(t, err.Error(), tc.dir)
			}
		})
	}
}

// TestRepo_argv checks each operation's exact argv and working directory,
// and that only identity show has operands.
func TestRepo_argv(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		sample string
		argv   []string
		call   func(*repo.Repo) error
	}{
		{"status", "status-clean", statusArgv, func(r *repo.Repo) error {
			_, err := r.Status(context.Background())
			return err
		}},
		{"views", "view-list", viewListArgv, func(r *repo.Repo) error {
			_, err := r.Views(context.Background())
			return err
		}},
		{"tracked", "log-tracked", logArgv("a.txt"), func(r *repo.Repo) error {
			_, err := r.Tracked(context.Background(), "a.txt")
			return err
		}},
		{"whoami", "identity-whoami", whoamiArgv, func(r *repo.Repo) error {
			_, err := r.Whoami(context.Background())
			return err
		}},
		{"identity show", "identity-show", showArgv("golden"), func(r *repo.Repo) error {
			_, err := r.IdentityByName(context.Background(), "golden")
			return err
		}},
		{"remotes", "remote-v", remoteArgv, func(r *repo.Repo) error {
			_, err := r.Remotes(context.Background())
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, sampleStep(t, tc.sample, tc.argv))
			require.NoError(t, tc.call(r))
			requireOneCall(t, script, tc.argv, testDir)
			if tc.name == "identity show" {
				require.Equal(t, []string{"golden"}, operands(script.Calls()[0].Args))
			} else {
				require.NotContains(t, script.Calls()[0].Args, "--")
			}
		})
	}

	t.Run("tracked never limits or names an operand", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "log-untracked", logArgv("c.txt")))
		_, err := r.Tracked(context.Background(), "c.txt")
		require.NoError(t, err)
		require.NoError(t, script.Done())
		args := script.Calls()[0].Args
		require.NotContains(t, args, "-n")
		require.NotContains(t, args, "--")
		for _, a := range args {
			require.False(t, strings.HasPrefix(a, "--limit"), "argv has %q", a)
		}
	})
}

func TestRepo_noCache(t *testing.T) {
	t.Parallel()
	r, script := newRepo(t,
		sampleStep(t, "status-clean", statusArgv),
		sampleStep(t, "status-dirty", statusArgv),
	)
	first, err := r.Status(context.Background())
	require.NoError(t, err)
	second, err := r.Status(context.Background())
	require.NoError(t, err)
	require.NoError(t, script.Done())
	require.Len(t, script.Calls(), 2)
	require.True(t, first.Clean)
	require.False(t, second.Clean)
}

func TestRepo_Status(t *testing.T) {
	t.Parallel()
	cases := []struct {
		sample string
		want   repo.Status
	}{
		{"status-clean", repo.Status{
			SchemaVersion:  1,
			RepositoryRoot: "/tmp/golden/work/main",
			View:           "dev",
			State:          "G3IPDFV4YS3KGK23ROF6IDLP5FSMAF7KHURMIHUUVM4FZNJ4BYXQ",
			Clean:          true,
			Entries:        []repo.StatusEntry{},
		}},
		{"status-dirty", repo.Status{
			SchemaVersion:  1,
			RepositoryRoot: "/tmp/golden/work/dirty",
			View:           "dev",
			State:          "LOSEUDDI5RFQNDGHMGN6AAGPYIQTPCC4GIZYWAWGBSHUHTP3D6HA",
			Entries: []repo.StatusEntry{
				{Path: "a.txt", Status: "modified", Code: "M"},
				{Path: "b.txt", Status: "deleted", Code: "D"},
				{Path: "d.txt", Status: "added", Code: "A"},
				{Path: "u.txt", Status: "untracked", Code: "?"},
			},
		}},
		{"status-conflicted", repo.Status{
			SchemaVersion:  1,
			RepositoryRoot: "/tmp/golden/work/conflict",
			View:           "dev",
			State:          "WTZPJC244BJR57ZTIDVU2B542VOYVS5KUMEDE3ULM7YWZLV7ULGA",
			Entries: []repo.StatusEntry{
				{Path: "a.txt", Status: "conflicted", Code: "C", Details: ptr("order conflict at line 1")},
			},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.sample, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, sampleStep(t, tc.sample, statusArgv))
			got, err := r.Status(context.Background())
			require.NoError(t, err)
			require.NoError(t, script.Done())
			require.Equal(t, tc.want, got)
		})
	}
}

func TestRepo_Views(t *testing.T) {
	t.Parallel()
	r, script := newRepo(t, sampleStep(t, "view-list", viewListArgv))
	got, err := r.Views(context.Background())
	require.NoError(t, err)
	require.NoError(t, script.Done())
	state := "G3IPDFV4YS3KGK23ROF6IDLP5FSMAF7KHURMIHUUVM4FZNJ4BYXQ"
	require.Equal(t, repo.ViewList{
		SchemaVersion:  1,
		Source:         "local",
		RepositoryRoot: ptr("/tmp/golden/work/main"),
		CurrentView:    ptr("feature"),
		Views: []repo.View{
			{
				Name:                 "dev",
				Scope:                "shared",
				ChangeCount:          2,
				OwnChangeCount:       ptr(2),
				InheritedChangeCount: ptr(0),
				State:                ptr(state),
			},
			{
				Name:                 "feature",
				Current:              true,
				Scope:                "draft",
				Parent:               ptr("dev"),
				ChangeCount:          2,
				OwnChangeCount:       ptr(0),
				InheritedChangeCount: ptr(2),
				State:                ptr(state),
			},
		},
	}, got)
}

func TestRepo_Tracked(t *testing.T) {
	t.Parallel()
	cases := []struct {
		sample, path string
		want         bool
	}{
		{"log-tracked", "a.txt", true},
		{"log-untracked", "c.txt", false},
	}
	for _, tc := range cases {
		t.Run(tc.sample, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, sampleStep(t, tc.sample, logArgv(tc.path)))
			got, err := r.Tracked(context.Background(), tc.path)
			require.NoError(t, err)
			require.NoError(t, script.Done())
			require.Equal(t, tc.want, got)
		})
	}

	t.Run("a nested path", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(logArgv("docs/a b.md"), "[]\n"))
		got, err := r.Tracked(context.Background(), "docs/a b.md")
		require.NoError(t, err)
		require.False(t, got)
		requireOneCall(t, script, logArgv("docs/a b.md"), testDir)
	})

	for _, path := range []string{"", ".", "/a.txt", "../a.txt", "a/../b", "a//b", "a/", "./a", "a\x00b"} {
		t.Run("refuses "+strings.ReplaceAll(path, "\x00", "NUL"), func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t)
			_, err := r.Tracked(context.Background(), path)
			require.Error(t, err)
			require.NoError(t, script.Done())
			require.Empty(t, script.Calls())
		})
	}
}

func TestRepo_Whoami(t *testing.T) {
	t.Parallel()
	t.Run("identity-whoami", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "identity-whoami", whoamiArgv))
		got, err := r.Whoami(context.Background())
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.Equal(t, repo.Identity{
			Name:  "golden",
			Email: "golden@example.invalid",
			ID:    "DXIO4VAR7L74F6VFMWEGW7PU5VVZTB5Y476CI4BYCHBDJJD7YV2A",
			Type:  "user",
			Usage: "personal",
		}, got)
	})

	t.Run("identity-whoami-none", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "identity-whoami-none", whoamiArgv))
		_, err := r.Whoami(context.Background())
		require.ErrorIs(t, err, repo.ErrNoIdentity)
		require.NoError(t, script.Done())
	})

	t.Run("the warning on stdout", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(whoamiArgv, "⚠ No default identity set\n"))
		_, err := r.Whoami(context.Background())
		require.ErrorIs(t, err, repo.ErrNoIdentity)
		require.NoError(t, script.Done())
	})
}

func TestRepo_IdentityByName(t *testing.T) {
	t.Parallel()
	t.Run("identity-show", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "identity-show", showArgv("golden")))
		got, err := r.IdentityByName(context.Background(), "golden")
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.Equal(t, repo.Identity{
			Name:  "golden",
			Email: "golden@example.invalid",
			ID:    "DXIO4VAR7L74F6VFMWEGW7PU5VVZTB5Y476CI4BYCHBDJJD7YV2A",
			Type:  "user",
			Usage: "personal",
		}, got)
	})

	t.Run("identity-show-missing", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "identity-show-missing", showArgv("nosuch")))
		_, err := r.IdentityByName(context.Background(), "nosuch")
		require.NoError(t, script.Done())
		require.ErrorIs(t, err, repo.ErrIdentityNotFound)
		var e *repo.Error
		require.ErrorAs(t, err, &e)
		require.Equal(t, repo.IdentityMissing, e.Kind)
		require.Equal(t, "identity show", e.Op)
		require.NotContains(t, err.Error(), "nosuch")
	})

	t.Run("an empty name", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t)
		_, err := r.IdentityByName(context.Background(), "")
		require.Error(t, err)
		require.NoError(t, script.Done())
		require.Empty(t, script.Calls())
	})

	t.Run("a name that looks like a flag stays an operand", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(showArgv("--json"), goldenString(t, "identity-show")))
		_, err := r.IdentityByName(context.Background(), "--json")
		require.NoError(t, err)
		requireOneCall(t, script, showArgv("--json"), testDir)
	})
}

func goldenString(t *testing.T, name string) string {
	t.Helper()
	return string(golden(t, name).Stdout)
}

func TestRepo_Remotes(t *testing.T) {
	t.Parallel()
	t.Run("remote-v", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "remote-v", remoteArgv))
		got, err := r.Remotes(context.Background())
		require.NoError(t, err)
		require.NoError(t, script.Done())

		want, err := repo.ParseProjectURL("https://tenant.atomic.storage/workspaces/w/projects/p/code")
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, "mirror", got[0].Name)
		require.True(t, want.Equal(got[0].URL), "mirror URL %q", got[0].URL)
		require.NotContains(t, got[0].URL.String(), "bob")
		require.NotContains(t, got[0].URL.String(), "secret")
		require.False(t, got[0].Default)
		require.Equal(t, "origin", got[1].Name)
		require.True(t, want.Equal(got[1].URL))
		require.True(t, got[1].Default)
	})

	t.Run("remote-v-none", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, sampleStep(t, "remote-v-none", remoteArgv))
		got, err := r.Remotes(context.Background())
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("empty stdout", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(remoteArgv, ""))
		got, err := r.Remotes(context.Background())
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.NotNil(t, got)
		require.Empty(t, got)
	})

	t.Run("a URL ParseRemoteURL refuses", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(remoteArgv, "other\thttps://alice:pw@example.com/somewhere\n"))
		got, err := r.Remotes(context.Background())
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.Equal(t, []repo.Remote{{Name: "other"}}, got)
	})

	shapes := []struct {
		name, stdout string
	}{
		{"a space instead of a tab", "origin https://bob:secret@tenant.atomic.storage/workspaces/w/projects/p\n"},
		{"no name", "\thttps://bob:secret@tenant.atomic.storage/workspaces/w/projects/p\n"},
		{"no URL", "origin\t\n"},
		{"two tabs", "origin\thttps://bob:secret@tenant.atomic.storage/workspaces/w/projects/p\textra\n"},
		{"text after the marker", "origin\thttps://bob:secret@tenant.atomic.storage/workspaces/w/projects/p (default) extra\n"},
		{"another marker", "origin\thttps://bob:secret@tenant.atomic.storage/workspaces/w/projects/p (fetch)\n"},
		{"a blank line between remotes", "a\thttps://bob:secret@x.example/workspaces/w/projects/p\n\nb\thttps://y.example/workspaces/w/projects/p\n"},
		{"the none line beside a remote", "No remotes configured.\nmirror\thttps://bob:secret@x.example/workspaces/w/projects/p\n"},
		{"a heading", "Remotes:\n"},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, stdoutStep(remoteArgv, tc.stdout))
			got, err := r.Remotes(context.Background())
			require.NoError(t, script.Done())
			require.ErrorIs(t, err, repo.ErrSchema)
			require.Nil(t, got)
			require.NotContains(t, err.Error(), "bob")
			require.NotContains(t, err.Error(), "secret")
			requireNoOutput(t, err, []byte(tc.stdout), "remote")
		})
	}
}

func TestReadVersion(t *testing.T) {
	t.Parallel()
	t.Run("version", func(t *testing.T) {
		t.Parallel()
		script := atomicclitest.New(sampleStep(t, "version", versionArgv))
		got, err := repo.ReadVersion(context.Background(), newClient(t, script), testHome)
		require.NoError(t, err)
		requireOneCall(t, script, versionArgv, testHome)
		require.Equal(t, repo.Version{Major: 0, Minor: 22, Patch: 1}, got)
		require.True(t, got.Tested())
	})

	lines := []struct {
		stdout string
		want   repo.Version
		tested bool
	}{
		{"atomic 0.22.0\n", repo.Version{0, 22, 0}, true},
		{"atomic 0.22.17-rc.1 (abc123)\nmore\n", repo.Version{0, 22, 17}, true},
		{"atomic 0.23.0\n", repo.Version{0, 23, 0}, false},
		{"atomic 0.21.9\n", repo.Version{0, 21, 9}, false},
		{"atomic 1.0.0\n", repo.Version{1, 0, 0}, false},
		{"atomic 1.22.0", repo.Version{1, 22, 0}, false},
	}
	for _, tc := range lines {
		t.Run(strings.TrimSpace(tc.stdout), func(t *testing.T) {
			t.Parallel()
			script := atomicclitest.New(stdoutStep(versionArgv, tc.stdout))
			got, err := repo.ReadVersion(context.Background(), newClient(t, script), testHome)
			require.NoError(t, err)
			require.NoError(t, script.Done())
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.tested, got.Tested())
		})
	}

	for _, stdout := range []string{"atomic\n", "", "atomic v0.22.1\n", "Atomic 0.22.1\n", "\natomic 0.22.1\n", "atomic 0.22\n", "atomic 99999999999999999999.0.0\n"} {
		t.Run("refuses "+strings.TrimSpace(stdout), func(t *testing.T) {
			t.Parallel()
			script := atomicclitest.New(stdoutStep(versionArgv, stdout))
			_, err := repo.ReadVersion(context.Background(), newClient(t, script), testHome)
			require.ErrorIs(t, err, repo.ErrSchema)
			require.NoError(t, script.Done())
		})
	}

	t.Run("a failed run is classified", func(t *testing.T) {
		t.Parallel()
		script := atomicclitest.New(atomicclitest.Step{Args: versionArgv, Result: atomiccli.Result{ExitCode: 134, Stderr: []byte("thread 'main' panicked\n")}})
		_, err := repo.ReadVersion(context.Background(), newClient(t, script), testHome)
		require.NoError(t, script.Done())
		var e *repo.Error
		require.ErrorAs(t, err, &e)
		require.Equal(t, "version", e.Op)
		require.Equal(t, repo.Panic, e.Kind)
	})

	t.Run("refuses a nil runner and a relative dir", func(t *testing.T) {
		t.Parallel()
		_, err := repo.ReadVersion(context.Background(), nil, testHome)
		require.Error(t, err)
		script := atomicclitest.New()
		_, err = repo.ReadVersion(context.Background(), newClient(t, script), "home/test")
		require.Error(t, err)
		require.NoError(t, script.Done())
		require.Empty(t, script.Calls())
	})
}

// TestRepo_failures checks that a failed run comes back as the classified
// *Error with the operation's Op.
func TestRepo_failures(t *testing.T) {
	t.Parallel()
	status := func(r *repo.Repo) error { _, err := r.Status(context.Background()); return err }
	cases := []struct {
		sample string
		argv   []string
		call   func(*repo.Repo) error
		op     string
		kind   repo.Kind
	}{
		{"status-locked", statusArgv, status, "status", repo.Locked},
		{"status-moved", statusArgv, status, "status", repo.MovedWorkingCopy},
		{"status-not-repository", statusArgv, status, "status", repo.NotRepository},
		{"log-locked", logArgv("a.txt"), func(r *repo.Repo) error {
			_, err := r.Tracked(context.Background(), "a.txt")
			return err
		}, "log", repo.Locked},
	}
	for _, tc := range cases {
		t.Run(tc.sample, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, sampleStep(t, tc.sample, tc.argv))
			err := tc.call(r)
			require.NoError(t, script.Done())
			var e *repo.Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.op, e.Op)
			require.Equal(t, tc.kind, e.Kind)
			var exitErr *atomiccli.ExitError
			require.ErrorAs(t, err, &exitErr)
		})
	}

	// A runner error, with each op it can carry.
	runErr := errors.New("runner broke")
	ops := []struct {
		op   string
		argv []string
		call func(*repo.Repo) error
	}{
		{"status", statusArgv, status},
		{"view list", viewListArgv, func(r *repo.Repo) error { _, err := r.Views(context.Background()); return err }},
		{"log", logArgv("a.txt"), func(r *repo.Repo) error { _, err := r.Tracked(context.Background(), "a.txt"); return err }},
		{"identity whoami", whoamiArgv, func(r *repo.Repo) error { _, err := r.Whoami(context.Background()); return err }},
		{"identity show", showArgv("x"), func(r *repo.Repo) error { _, err := r.IdentityByName(context.Background(), "x"); return err }},
		{"remote", remoteArgv, func(r *repo.Repo) error { _, err := r.Remotes(context.Background()); return err }},
	}
	for _, tc := range ops {
		t.Run("runner error: "+tc.op, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, atomicclitest.Step{Args: tc.argv, Err: runErr})
			err := tc.call(r)
			require.NoError(t, script.Done())
			var e *repo.Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.op, e.Op)
			require.Equal(t, repo.Internal, e.Kind)
			require.ErrorIs(t, err, runErr)
			require.NotErrorIs(t, err, repo.ErrIdentityNotFound)
		})
	}
}

// edit decodes doc, applies f to it and encodes it again.
func edit(t *testing.T, doc []byte, f func(map[string]any)) []byte {
	t.Helper()
	var v map[string]any
	require.NoError(t, json.Unmarshal(doc, &v))
	f(v)
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// elem returns the i'th element of the array at key in v, as an object.
func elem(v map[string]any, key string, i int) map[string]any {
	return v[key].([]any)[i].(map[string]any)
}

// requireNoOutput checks that err's text holds no key, string value or word
// of stdout, other than ones that are part of ErrSchema's text or of op.
func requireNoOutput(t *testing.T, err error, stdout []byte, op string) {
	t.Helper()
	allowed := repo.ErrSchema.Error() + ": " + op
	var tokens []string
	var v any
	if json.Unmarshal(stdout, &v) == nil {
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case map[string]any:
				for k, e := range v {
					tokens = append(tokens, k)
					walk(e)
				}
			case []any:
				for _, e := range v {
					walk(e)
				}
			case string:
				tokens = append(tokens, v)
			}
		}
		walk(v)
	} else {
		tokens = strings.Fields(string(stdout))
		for _, line := range strings.Split(string(stdout), "\n") {
			tokens = append(tokens, strings.Split(line, "\t")...)
		}
	}
	for _, tok := range tokens {
		if len(tok) < 3 || strings.Contains(allowed, tok) {
			continue
		}
		require.NotContains(t, err.Error(), tok, "the error repeats atomic's output")
	}
}

// TestRepo_schemaGuards checks that every document that is not what design
// §3.6 describes is ErrSchema, with an error that repeats none of it.
func TestRepo_schemaGuards(t *testing.T) {
	t.Parallel()
	statusDoc := golden(t, "status-dirty").Stdout
	conflictedDoc := golden(t, "status-conflicted").Stdout
	viewDoc := golden(t, "view-list").Stdout
	logDoc := golden(t, "log-tracked").Stdout
	whoamiDoc := golden(t, "identity-whoami").Stdout
	showDoc := golden(t, "identity-show").Stdout

	type guard struct {
		name   string
		stdout []byte
	}
	var statusCases, viewCases, logCases, whoamiCases, showCases []guard

	for _, k := range []string{"schema_version", "repository_root", "view", "clean", "needs_reindex", "entries"} {
		statusCases = append(statusCases, guard{"without " + k, edit(t, statusDoc, func(v map[string]any) { delete(v, k) })})
		statusCases = append(statusCases, guard{k + " null", edit(t, statusDoc, func(v map[string]any) { v[k] = nil })})
	}
	for _, k := range []string{"path", "status", "code"} {
		statusCases = append(statusCases, guard{"an entry without " + k, edit(t, statusDoc, func(v map[string]any) { delete(elem(v, "entries", 1), k) })})
		statusCases = append(statusCases, guard{"a conflicted entry without " + k, edit(t, conflictedDoc, func(v map[string]any) { delete(elem(v, "entries", 0), k) })})
	}
	statusCases = append(statusCases,
		guard{"schema_version 2", edit(t, statusDoc, func(v map[string]any) { v["schema_version"] = 2 })},
		guard{"schema_version 0", edit(t, statusDoc, func(v map[string]any) { v["schema_version"] = 0 })},
		guard{"a null entry", edit(t, statusDoc, func(v map[string]any) { v["entries"] = []any{nil} })},
		guard{"entries not an array", edit(t, statusDoc, func(v map[string]any) { v["entries"] = map[string]any{} })},
		guard{"clean a string", edit(t, statusDoc, func(v map[string]any) { v["clean"] = "no" })},
		guard{"truncated", statusDoc[:len(statusDoc)/2]},
		guard{"not JSON", []byte("<html>oops</html>\n")},
		guard{"an array", []byte("[]")},
		guard{"null", []byte("null")},
		guard{"empty", nil},
	)

	for _, k := range []string{"schema_version", "source", "current_view", "views"} {
		viewCases = append(viewCases, guard{"without " + k, edit(t, viewDoc, func(v map[string]any) { delete(v, k) })})
	}
	for _, k := range []string{"name", "current", "scope", "parent", "change_count", "state"} {
		for i := range 2 {
			viewCases = append(viewCases, guard{"view " + string(rune('0'+i)) + " without " + k, edit(t, viewDoc, func(v map[string]any) { delete(elem(v, "views", i), k) })})
		}
	}
	viewCases = append(viewCases,
		guard{"schema_version 2", edit(t, viewDoc, func(v map[string]any) { v["schema_version"] = 2 })},
		guard{"source remote", edit(t, viewDoc, func(v map[string]any) { v["source"] = "remote" })},
		guard{"views null", edit(t, viewDoc, func(v map[string]any) { v["views"] = nil })},
		guard{"truncated", viewDoc[:len(viewDoc)/2]},
		guard{"not JSON", []byte("<html>oops</html>\n")},
	)

	logCases = append(logCases,
		guard{"an element without hash", edit2Array(t, logDoc, func(e map[string]any) { delete(e, "hash") })},
		guard{"an element with an empty hash", edit2Array(t, logDoc, func(e map[string]any) { e["hash"] = "" })},
		guard{"a null element", []byte("[null]")},
		guard{"an object", []byte(`{"hash":"ABC"}`)},
		guard{"null", []byte("null")},
		guard{"empty", nil},
		guard{"truncated", logDoc[:len(logDoc)/2]},
		guard{"not JSON", []byte("<html>oops</html>\n")},
	)

	for _, k := range []string{"name", "id"} {
		whoamiCases = append(whoamiCases,
			guard{"without " + k, edit(t, whoamiDoc, func(v map[string]any) { delete(v, k) })},
			guard{"empty " + k, edit(t, whoamiDoc, func(v map[string]any) { v[k] = "" })},
		)
		showCases = append(showCases,
			guard{"without " + k, edit(t, showDoc, func(v map[string]any) { delete(v, k) })},
			guard{"empty " + k, edit(t, showDoc, func(v map[string]any) { v[k] = "" })},
		)
	}
	for _, g := range []guard{{"an array", []byte("[]")}, {"not JSON", []byte("<html>oops</html>\n")}, {"empty", nil}} {
		whoamiCases = append(whoamiCases, g)
		showCases = append(showCases, g)
	}

	groups := []struct {
		op    string
		argv  []string
		cases []guard
		call  func(*repo.Repo) error
	}{
		{"status", statusArgv, statusCases, func(r *repo.Repo) error { _, err := r.Status(context.Background()); return err }},
		{"view list", viewListArgv, viewCases, func(r *repo.Repo) error { _, err := r.Views(context.Background()); return err }},
		{"log", logArgv("a.txt"), logCases, func(r *repo.Repo) error { _, err := r.Tracked(context.Background(), "a.txt"); return err }},
		{"identity whoami", whoamiArgv, whoamiCases, func(r *repo.Repo) error { _, err := r.Whoami(context.Background()); return err }},
		{"identity show", showArgv("golden"), showCases, func(r *repo.Repo) error {
			_, err := r.IdentityByName(context.Background(), "golden")
			return err
		}},
	}
	for _, g := range groups {
		for _, tc := range g.cases {
			t.Run(g.op+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r, script := newRepo(t, stdoutStep(g.argv, string(tc.stdout)))
				err := g.call(r)
				require.NoError(t, script.Done())
				require.ErrorIs(t, err, repo.ErrSchema)
				require.Contains(t, err.Error(), g.op)
				require.NotContains(t, err.Error(), "/tmp/golden")
				require.NotContains(t, err.Error(), "repository_root")
				requireNoOutput(t, err, tc.stdout, g.op)
			})
		}
	}
}

// edit2Array decodes a JSON array of objects, applies f to its first element
// and encodes it again.
func edit2Array(t *testing.T, doc []byte, f func(map[string]any)) []byte {
	t.Helper()
	var v []map[string]any
	require.NoError(t, json.Unmarshal(doc, &v))
	require.NotEmpty(t, v)
	f(v[0])
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// TestRepo_serialised checks that the Repo's own mutex keeps one command in
// the runner at a time. It uses a recording RunnerFunc rather than a Script,
// whose own lock would hide a missing one.
func TestRepo_serialised(t *testing.T) {
	t.Parallel()
	statusRes := golden(t, "status-clean")
	viewsRes := golden(t, "view-list")

	var inFlight, peak, calls atomic.Int32
	runner := atomiccli.RunnerFunc(func(_ context.Context, c atomiccli.Cmd) (atomiccli.Result, error) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		for range 50 {
			runtime.Gosched()
		}
		calls.Add(1)
		inFlight.Add(-1)
		switch {
		case slices.Equal(c.Args, statusArgv):
			return statusRes, nil
		case slices.Equal(c.Args, viewListArgv):
			return viewsRes, nil
		}
		return atomiccli.Result{}, errors.New("unexpected argv")
	})
	c, err := atomiccli.NewClient(runner, testBin, []string{"HOME=" + testHome})
	require.NoError(t, err)
	r, err := repo.Open(c, testDir)
	require.NoError(t, err)

	const goroutines, rounds = 8, 20
	errs := make(chan error, goroutines*rounds*2)
	for range goroutines {
		go func() {
			for range rounds {
				_, err := r.Status(context.Background())
				errs <- err
				_, err = r.Views(context.Background())
				errs <- err
			}
		}()
	}
	for range goroutines * rounds * 2 {
		require.NoError(t, <-errs)
	}
	require.Equal(t, int32(goroutines*rounds*2), calls.Load())
	require.Equal(t, int32(1), peak.Load())
}

// TestRepo_schemaVersionFirst checks that a document of another version says
// so, even when the fields it changed would fail first.
func TestRepo_schemaVersionFirst(t *testing.T) {
	t.Parallel()
	cases := []struct {
		op     string
		argv   []string
		stdout []byte
		call   func(*repo.Repo) error
	}{
		{"status", statusArgv, edit(t, golden(t, "status-dirty").Stdout, func(v map[string]any) {
			v["schema_version"] = 2
			delete(v, "entries")
			v["clean"] = "no"
		}), func(r *repo.Repo) error { _, err := r.Status(context.Background()); return err }},
		{"view list", viewListArgv, edit(t, golden(t, "view-list").Stdout, func(v map[string]any) {
			v["schema_version"] = 2
			delete(v, "views")
		}), func(r *repo.Repo) error { _, err := r.Views(context.Background()); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, stdoutStep(tc.argv, string(tc.stdout)))
			err := tc.call(r)
			require.NoError(t, script.Done())
			require.ErrorIs(t, err, repo.ErrSchema)
			require.Contains(t, err.Error(), "unsupported document version")
		})
	}

	t.Run("a schema_version that is not an integer", func(t *testing.T) {
		t.Parallel()
		stdout := edit(t, golden(t, "status-clean").Stdout, func(v map[string]any) { v["schema_version"] = "1" })
		r, script := newRepo(t, stdoutStep(statusArgv, string(stdout)))
		_, err := r.Status(context.Background())
		require.NoError(t, script.Done())
		require.ErrorIs(t, err, repo.ErrSchema)
	})
}

// TestRepo_Whoami_documentWins checks that an identity document on stdout is
// returned even when the no-default warning appears somewhere.
func TestRepo_Whoami_documentWins(t *testing.T) {
	t.Parallel()
	doc := golden(t, "identity-whoami").Stdout
	cases := []struct {
		name string
		res  atomiccli.Result
		want string
	}{
		{"the warning on stderr", atomiccli.Result{Stdout: doc, Stderr: []byte("⚠ No default identity set\n")}, "golden"},
		{"the phrase in the name", atomiccli.Result{Stdout: edit(t, doc, func(v map[string]any) { v["name"] = "No default identity set" })}, "No default identity set"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, atomicclitest.Step{Args: whoamiArgv, Result: tc.res})
			got, err := r.Whoami(context.Background())
			require.NoError(t, err)
			require.NoError(t, script.Done())
			require.Equal(t, tc.want, got.Name)
		})
	}
}
