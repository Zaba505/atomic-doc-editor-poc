package repo_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

const (
	cloneParent = "/work"
	cloneDir    = "/work/docs"
	cloneURL    = "https://tenant.atomic.storage/workspaces/W/projects/P/code"
)

func cloneArgv(view, timeout, url, dir string) []string {
	return []string{"--no-color", "clone", "--view=" + view, "--timeout=" + timeout, "--", url, dir}
}

func pushArgv(view, timeout, identity string) []string {
	return []string{"--no-color", "push", "--from-view=" + view, "--to-view=" + view, "--timeout=" + timeout, "--identity=" + identity, "--", "origin"}
}

var remoteViewsArgv = []string{"--no-color", "view", "list", "--remote=origin", "--json"}

// project parses s, which must be a valid project URL.
func project(t *testing.T, s string) repo.ProjectURL {
	t.Helper()
	u, err := repo.ParseProjectURL(s)
	require.NoError(t, err)
	return u
}

// cloneRequest is a valid request, which a test may change.
func cloneRequest(t *testing.T) repo.CloneRequest {
	t.Helper()
	return repo.CloneRequest{
		Project:        project(t, cloneURL),
		View:           "dev",
		Parent:         cloneParent,
		Dir:            cloneDir,
		RequestTimeout: 60 * time.Second,
	}
}

// pushRequest is a valid request, which a test may change.
func pushRequest() repo.PushRequest {
	return repo.PushRequest{Remote: "origin", View: "dev", Identity: "golden", RequestTimeout: 5 * time.Second}
}

// runClone runs Clone behind a real atomiccli.Client and a Script that
// expects exactly steps.
func runClone(t *testing.T, req repo.CloneRequest, steps ...atomicclitest.Step) (*atomicclitest.Script, error) {
	t.Helper()
	script := atomicclitest.New(steps...)
	err := repo.Clone(context.Background(), newClient(t, script), req)
	return script, err
}

// requireClassified checks that err is an *repo.Error with op and kind, and
// returns it.
func requireClassified(t *testing.T, err error, op string, kind repo.Kind) *repo.Error {
	t.Helper()
	var e *repo.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, op, e.Op)
	require.Equal(t, kind, e.Kind, "kind %s", e.Kind)
	return e
}

func TestClone(t *testing.T) {
	t.Parallel()

	t.Run("runs the pinned argv in the parent", func(t *testing.T) {
		t.Parallel()
		req := cloneRequest(t)
		// Given without /code and in another case; the argv holds the
		// normalised …/code form.
		req.Project = project(t, "HTTPS://Tenant.Atomic.Storage/workspaces/W/projects/P")
		argv := cloneArgv("dev", "60", cloneURL, cloneDir)
		script, err := runClone(t, req, atomicclitest.Step{Args: argv, Result: golden(t, "synthetic/clone-success")})
		require.NoError(t, err)
		require.NoError(t, script.Done())
		calls := script.Calls()
		require.Len(t, calls, 1)
		require.Equal(t, testBin, calls[0].Path)
		require.Equal(t, cloneParent, calls[0].Dir)
		require.Equal(t, argv, calls[0].Args)
		require.Equal(t, []string{cloneURL, cloneDir}, operands(calls[0].Args))
		require.Equal(t, []string{"HOME=" + testHome}, calls[0].Env)
	})

	t.Run("timeout is in whole seconds", func(t *testing.T) {
		t.Parallel()
		req := cloneRequest(t)
		req.RequestTimeout = 2 * time.Minute
		argv := cloneArgv("dev", "120", cloneURL, cloneDir)
		script, err := runClone(t, req, atomicclitest.Step{Args: argv})
		require.NoError(t, err)
		require.NoError(t, script.Done())
	})

	t.Run("succeeds on exit 0 whatever stdout says", func(t *testing.T) {
		t.Parallel()
		argv := cloneArgv("dev", "60", cloneURL, cloneDir)
		res := atomiccli.Result{Stdout: []byte("Cloning from " + cloneURL + " into " + cloneDir + "...\nView 'dev' not found on remote — starting empty\n")}
		script, err := runClone(t, cloneRequest(t), atomicclitest.Step{Args: argv, Result: res})
		require.NoError(t, err)
		require.NoError(t, script.Done())
	})

	t.Run("an empty identity leaves out --identity, so atomic pushes as its default", func(t *testing.T) {
		t.Parallel()
		argv := []string{"--no-color", "push", "--from-view=dev", "--to-view=dev", "--timeout=5", "--", "origin"}
		r, script := newRepo(t, atomicclitest.Step{Args: argv})
		req := pushRequest()
		req.Identity = ""
		_, err := r.Push(context.Background(), req)
		require.NoError(t, err)
		requireOneCall(t, script, argv, testDir)
	})

	t.Run("refuses a malformed request and runs nothing", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			edit func(*repo.CloneRequest)
		}{
			{"zero project", func(r *repo.CloneRequest) { r.Project = repo.ProjectURL{} }},
			{"empty view", func(r *repo.CloneRequest) { r.View = "" }},
			{"view with NUL", func(r *repo.CloneRequest) { r.View = "d\x00ev" }},
			{"relative parent", func(r *repo.CloneRequest) { r.Parent = "work"; r.Dir = "work/docs" }},
			{"unclean parent", func(r *repo.CloneRequest) { r.Parent = "/work/"; r.Dir = "/work/docs" }},
			{"relative dir", func(r *repo.CloneRequest) { r.Dir = "docs" }},
			{"unclean dir", func(r *repo.CloneRequest) { r.Dir = "/work/x/../docs" }},
			{"dir not in parent", func(r *repo.CloneRequest) { r.Dir = "/other/docs" }},
			{"dir two levels below parent", func(r *repo.CloneRequest) { r.Dir = "/work/a/docs" }},
			{"dir is parent", func(r *repo.CloneRequest) { r.Parent = "/"; r.Dir = "/" }},
			{"zero timeout", func(r *repo.CloneRequest) { r.RequestTimeout = 0 }},
			{"timeout under 1s", func(r *repo.CloneRequest) { r.RequestTimeout = 999 * time.Millisecond }},
			{"negative timeout", func(r *repo.CloneRequest) { r.RequestTimeout = -time.Second }},
			{"fractional timeout", func(r *repo.CloneRequest) { r.RequestTimeout = 1500 * time.Millisecond }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req := cloneRequest(t)
				tc.edit(&req)
				script, err := runClone(t, req)
				require.Error(t, err)
				require.Empty(t, script.Calls())
				require.NoError(t, script.Done())
				for _, s := range []string{"tenant.atomic.storage", "/work", "docs"} {
					require.NotContains(t, err.Error(), s)
				}
			})
		}
	})

	t.Run("refuses a nil runner", func(t *testing.T) {
		t.Parallel()
		require.Error(t, repo.Clone(context.Background(), nil, cloneRequest(t)))
	})

	t.Run("classifies every failure", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			sample string
			kind   repo.Kind
		}{
			{"clone-closed-port", repo.Offline},
			{"clone-http-401", repo.Auth},
			{"clone-http-404", repo.RemoteNotFound},
			{"clone-target-exists", repo.TargetExists},
		}
		for _, tc := range cases {
			t.Run(tc.sample, func(t *testing.T) {
				t.Parallel()
				res := golden(t, tc.sample)
				argv := cloneArgv("dev", "60", cloneURL, cloneDir)
				script, err := runClone(t, cloneRequest(t), atomicclitest.Step{Args: argv, Result: res})
				require.NoError(t, script.Done())
				e := requireClassified(t, err, "clone", tc.kind)
				require.Equal(t, res.ExitCode, e.Exit)
				var exitErr *atomiccli.ExitError
				require.ErrorAs(t, err, &exitErr)
			})
		}
	})

	t.Run("closed port keeps the last ✗ line and the stages", func(t *testing.T) {
		t.Parallel()
		argv := cloneArgv("dev", "60", cloneURL, cloneDir)
		_, err := runClone(t, cloneRequest(t), atomicclitest.Step{Args: argv, Result: golden(t, "clone-closed-port")})
		e := requireClassified(t, err, "clone", repo.Offline)
		require.Equal(t, "Remote operation failed: Failed to connect: Failed to connect to remote: http://127.0.0.1:50429/workspaces/w/projects/p/code", e.Message)
		require.Equal(t, []string{"Failed to fetch from remote"}, e.Stages)
	})

	t.Run("a deadline is Timeout", func(t *testing.T) {
		t.Parallel()
		argv := cloneArgv("dev", "60", cloneURL, cloneDir)
		script, err := runClone(t, cloneRequest(t), atomicclitest.Step{Args: argv, Err: context.DeadlineExceeded})
		require.NoError(t, script.Done())
		requireClassified(t, err, "clone", repo.Timeout)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("a cancellation is returned", func(t *testing.T) {
		t.Parallel()
		argv := cloneArgv("dev", "60", cloneURL, cloneDir)
		script, err := runClone(t, cloneRequest(t), atomicclitest.Step{Args: argv, Err: context.Canceled})
		require.NoError(t, script.Done())
		require.ErrorIs(t, err, context.Canceled)
		var e *repo.Error
		require.ErrorAs(t, err, &e)
		require.Equal(t, "clone", e.Op)
	})
}

func TestRepo_Push(t *testing.T) {
	t.Parallel()

	t.Run("runs the pinned argv in the working copy", func(t *testing.T) {
		t.Parallel()
		argv := pushArgv("dev", "60", "work laptop")
		r, script := newRepo(t, atomicclitest.Step{Args: argv})
		req := pushRequest()
		req.Identity = "work laptop"
		req.RequestTimeout = time.Minute
		_, err := r.Push(context.Background(), req)
		require.NoError(t, err)
		requireOneCall(t, script, argv, testDir)
		args := script.Calls()[0].Args
		require.Equal(t, []string{"origin"}, operands(args))
		for _, banned := range []string{"--force", "--dry-run", "-n"} {
			require.NotContains(t, args, banned)
		}
	})

	t.Run("an empty identity leaves out --identity, so atomic pushes as its default", func(t *testing.T) {
		t.Parallel()
		argv := []string{"--no-color", "push", "--from-view=dev", "--to-view=dev", "--timeout=5", "--", "origin"}
		r, script := newRepo(t, atomicclitest.Step{Args: argv})
		req := pushRequest()
		req.Identity = ""
		_, err := r.Push(context.Background(), req)
		require.NoError(t, err)
		requireOneCall(t, script, argv, testDir)
	})

	t.Run("refuses a malformed request and runs nothing", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			edit func(*repo.PushRequest)
		}{
			{"empty remote", func(r *repo.PushRequest) { r.Remote = "" }},
			{"another remote", func(r *repo.PushRequest) { r.Remote = "upstream" }},
			{"origin with a space", func(r *repo.PushRequest) { r.Remote = "origin " }},
			{"empty view", func(r *repo.PushRequest) { r.View = "" }},
			{"identity with NUL", func(r *repo.PushRequest) { r.Identity = "gol\x00den" }},
			{"zero timeout", func(r *repo.PushRequest) { r.RequestTimeout = 0 }},
			{"timeout under 1s", func(r *repo.PushRequest) { r.RequestTimeout = 500 * time.Millisecond }},
			{"fractional timeout", func(r *repo.PushRequest) { r.RequestTimeout = 2500 * time.Millisecond }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r, script := newRepo(t)
				req := pushRequest()
				tc.edit(&req)
				got, err := r.Push(context.Background(), req)
				require.Error(t, err)
				require.Zero(t, got)
				require.Empty(t, script.Calls())
				require.NoError(t, script.Done())
				require.NotContains(t, err.Error(), "golden")
			})
		}
	})

	t.Run("fills Summary from the synthetic success sample", func(t *testing.T) {
		t.Parallel()
		argv := pushArgv("feature", "60", "golden")
		r, script := newRepo(t, sampleStep(t, "synthetic/push-success", argv))
		req := pushRequest()
		req.View = "feature"
		req.RequestTimeout = time.Minute
		got, err := r.Push(context.Background(), req)
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.Equal(t, repo.PushResult{Summary: "Push complete: 1 view synced (2 changes stored) to origin"}, got)
	})

	t.Run("sets UpToDate from the synthetic up-to-date sample", func(t *testing.T) {
		t.Parallel()
		argv := pushArgv("feature", "60", "golden")
		r, script := newRepo(t, sampleStep(t, "synthetic/push-up-to-date", argv))
		req := pushRequest()
		req.View = "feature"
		req.RequestTimeout = time.Minute
		got, err := r.Push(context.Background(), req)
		require.NoError(t, err)
		require.NoError(t, script.Done())
		require.Equal(t, repo.PushResult{UpToDate: true}, got)
	})

	t.Run("parses stdout", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, stdout string
			want         repo.PushResult
		}{
			{"empty", "", repo.PushResult{}},
			{"up to date with CR and spaces", "Pushing to origin (x)\r\n✓ Already up to date  \r\n", repo.PushResult{UpToDate: true}},
			{"summary with CR and spaces", "Pushing to origin (x)\r\n\r\n  ✓  Push complete: 1 view synced to origin \r\n", repo.PushResult{Summary: "Push complete: 1 view synced to origin"}},
			{"summary without a glyph", "Push complete: done\n", repo.PushResult{Summary: "Push complete: done"}},
			{"the first summary wins", "✓ Push complete: one\n✓ Push complete: two\n", repo.PushResult{Summary: "Push complete: one"}},
			{"not a summary mid-line", "note: Push complete: no\n", repo.PushResult{}},
			{"a lower-case already is not up to date", "  ✓ dev already up to date\n", repo.PushResult{}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				argv := pushArgv("dev", "5", "golden")
				r, _ := newRepo(t, stdoutStep(argv, tc.stdout))
				got, err := r.Push(context.Background(), pushRequest())
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			})
		}
	})

	t.Run("stage lines on stderr are not the result", func(t *testing.T) {
		t.Parallel()
		argv := pushArgv("dev", "5", "golden")
		res := atomiccli.Result{Stderr: []byte("✓ Connected\n✓ Push complete; remote union contains proposed patches\n✓ Push complete: on stderr\n✓ Already up to date\n")}
		r, _ := newRepo(t, atomicclitest.Step{Args: argv, Result: res})
		got, err := r.Push(context.Background(), pushRequest())
		require.NoError(t, err)
		require.Equal(t, repo.PushResult{}, got)
	})

	t.Run("✓ Connected beside a non-zero exit is a failure", func(t *testing.T) {
		t.Parallel()
		argv := pushArgv("dev", "5", "golden")
		res := golden(t, "push-closed-port")
		res.Stdout = append(res.Stdout, []byte("\n✓ Push complete: not really\n✓ Already up to date\n")...)
		r, _ := newRepo(t, atomicclitest.Step{Args: argv, Result: res})
		got, err := r.Push(context.Background(), pushRequest())
		require.Error(t, err)
		require.Zero(t, got)
		require.Contains(t, string(res.Stderr), "✓ Connected")
	})

	t.Run("classifies every failure", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			sample        string
			view, timeout string
			identity      string
			kind          repo.Kind
		}{
			{"push-closed-port", "dev", "5", "golden", repo.Offline},
			{"push-http-401", "dev", "5", "golden", repo.Auth},
			{"push-http-404", "dev", "5", "golden", repo.RemoteNotFound},
			{"push-http-409", "dev", "5", "golden", repo.RemoteRejected},
			{"push-http-413", "dev", "5", "golden", repo.RemoteRejected},
			{"push-bad-identity", "dev", "5", "nosuch", repo.IdentityMissing},
			{"push-no-origin", "dev", "5", "golden", repo.RemoteNotConfigured},
			{"synthetic/push-diverged", "dev", "60", "golden", repo.Diverged},
			{"synthetic/push-identity-mismatch", "feature", "60", "golden", repo.Diverged},
			{"synthetic/push-missing-patch", "feature", "60", "golden", repo.PushUnverified},
			{"synthetic/push-verify-failed", "feature", "60", "golden", repo.PushUnverified},
		}
		for _, tc := range cases {
			t.Run(tc.sample, func(t *testing.T) {
				t.Parallel()
				argv := pushArgv(tc.view, tc.timeout, tc.identity)
				r, script := newRepo(t, sampleStep(t, tc.sample, argv))
				req := repo.PushRequest{Remote: "origin", View: tc.view, Identity: tc.identity}
				req.RequestTimeout = 5 * time.Second
				if tc.timeout == "60" {
					req.RequestTimeout = time.Minute
				}
				got, err := r.Push(context.Background(), req)
				requireOneCall(t, script, argv, testDir)
				require.Zero(t, got)
				e := requireClassified(t, err, "push", tc.kind)
				require.Equal(t, golden(t, tc.sample).ExitCode, e.Exit)
				var exitErr *atomiccli.ExitError
				require.ErrorAs(t, err, &exitErr)
			})
		}
	})

	t.Run("exit codes of the identity and remote failures", func(t *testing.T) {
		t.Parallel()
		for sample, kind := range map[string]repo.Kind{"push-bad-identity": repo.IdentityMissing, "push-no-origin": repo.RemoteNotConfigured} {
			identity := "golden"
			if sample == "push-bad-identity" {
				identity = "nosuch"
			}
			r, _ := newRepo(t, sampleStep(t, sample, pushArgv("dev", "5", identity)))
			req := pushRequest()
			req.Identity = identity
			_, err := r.Push(context.Background(), req)
			e := requireClassified(t, err, "push", kind)
			require.Equal(t, 4, e.Exit)
		}
		r, _ := newRepo(t, sampleStep(t, "synthetic/push-diverged", pushArgv("dev", "60", "golden")))
		req := pushRequest()
		req.RequestTimeout = time.Minute
		_, err := r.Push(context.Background(), req)
		require.Equal(t, 3, requireClassified(t, err, "push", repo.Diverged).Exit)
	})

	t.Run("closed port keeps the last ✗ line and the stages", func(t *testing.T) {
		t.Parallel()
		r, _ := newRepo(t, sampleStep(t, "push-closed-port", pushArgv("dev", "5", "golden")))
		_, err := r.Push(context.Background(), pushRequest())
		e := requireClassified(t, err, "push", repo.Offline)
		require.Equal(t, "Remote operation failed: Failed to connect: Failed to connect to remote: http://127.0.0.1:50429/workspaces/w/projects/p/code", e.Message)
		require.Equal(t, []string{"Failed to fetch remote metadata"}, e.Stages)
	})

	t.Run("a runner error is classified", func(t *testing.T) {
		t.Parallel()
		runErr := errors.New("runner broke")
		r, _ := newRepo(t, atomicclitest.Step{Args: pushArgv("dev", "5", "golden"), Err: runErr})
		_, err := r.Push(context.Background(), pushRequest())
		requireClassified(t, err, "push", repo.Internal)
		require.ErrorIs(t, err, runErr)
	})
}

// remoteViewList is a remote list built from design §3.6: the fields a
// remote list leaves null are null.
const remoteViewList = `{
  "schema_version": 1,
  "source": "remote",
  "repository_root": null,
  "remote": "origin",
  "current_view": null,
  "views": [
    {
      "name": "dev",
      "current": false,
      "scope": "shared",
      "parent": null,
      "change_count": 3,
      "own_change_count": null,
      "inherited_change_count": null,
      "state": null,
      "set_id": null
    }
  ]
}`

func TestRepo_RemoteViews(t *testing.T) {
	t.Parallel()

	t.Run("decodes a remote list with null fields", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t, stdoutStep(remoteViewsArgv, remoteViewList))
		got, err := r.RemoteViews(context.Background(), "origin")
		require.NoError(t, err)
		requireOneCall(t, script, remoteViewsArgv, testDir)
		require.Equal(t, repo.ViewList{
			SchemaVersion: 1,
			Source:        "remote",
			Remote:        ptr("origin"),
			Views:         []repo.View{{Name: "dev", Scope: "shared", ChangeCount: 3}},
		}, got)
	})

	t.Run("refuses any remote but origin and runs nothing", func(t *testing.T) {
		t.Parallel()
		for _, remote := range []string{"", "upstream", "Origin", "--json", "origin "} {
			r, script := newRepo(t)
			got, err := r.RemoteViews(context.Background(), remote)
			require.Error(t, err)
			require.Zero(t, got)
			require.Empty(t, script.Calls())
		}
	})

	t.Run("schema guards", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			edit func(map[string]any)
		}{
			{"schema_version 2", func(v map[string]any) { v["schema_version"] = 2 }},
			{"source local", func(v map[string]any) { v["source"] = "local" }},
			{"no source", func(v map[string]any) { delete(v, "source") }},
			{"no views", func(v map[string]any) { delete(v, "views") }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				doc := edit(t, []byte(remoteViewList), tc.edit)
				r, _ := newRepo(t, stdoutStep(remoteViewsArgv, string(doc)))
				got, err := r.RemoteViews(context.Background(), "origin")
				require.ErrorIs(t, err, repo.ErrSchema)
				require.Contains(t, err.Error(), "remote views")
				require.Zero(t, got)
			})
		}
	})

	t.Run("the local list is not the remote's", func(t *testing.T) {
		t.Parallel()
		r, _ := newRepo(t, atomicclitest.Step{Args: remoteViewsArgv, Result: golden(t, "view-list")})
		_, err := r.RemoteViews(context.Background(), "origin")
		require.ErrorIs(t, err, repo.ErrSchema)
	})

	t.Run("classifies every failure", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			sample  string
			kind    repo.Kind
			message string
		}{
			{"view-list-remote-closed-port", repo.Offline, "Remote operation failed: Failed to connect to remote: http://127.0.0.1:50429/workspaces/w/projects/p/refs/views"},
			{"view-list-remote-http-404", repo.RemoteNotFound, "Remote operation failed: Repository not found: http://127.0.0.1:35193/workspaces/w/projects/p/refs/views"},
		}
		for _, tc := range cases {
			t.Run(tc.sample, func(t *testing.T) {
				t.Parallel()
				r, script := newRepo(t, sampleStep(t, tc.sample, remoteViewsArgv))
				got, err := r.RemoteViews(context.Background(), "origin")
				requireOneCall(t, script, remoteViewsArgv, testDir)
				require.Zero(t, got)
				e := requireClassified(t, err, "remote views", tc.kind)
				require.Equal(t, 4, e.Exit)
				require.Equal(t, tc.message, e.Message)
				// atomic 0.22.1 prints a single ✗ line here, so there
				// are no earlier stages (unlike clone and push).
				require.Empty(t, e.Stages)
			})
		}
	})
}

// TestRepo_remoteSerialised checks that Push and RemoteViews run one atomic
// command at a time under the Repo's mutex.
func TestRepo_remoteSerialised(t *testing.T) {
	t.Parallel()
	pushRes := golden(t, "synthetic/push-up-to-date")
	pushCmd := pushArgv("dev", "5", "golden")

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
		case slices.Equal(c.Args, pushCmd):
			return pushRes, nil
		case slices.Equal(c.Args, remoteViewsArgv):
			return atomiccli.Result{Stdout: []byte(remoteViewList)}, nil
		}
		return atomiccli.Result{}, errors.New("unexpected argv: " + strings.Join(c.Args, " "))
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
				_, err := r.Push(context.Background(), pushRequest())
				errs <- err
				_, err = r.RemoteViews(context.Background(), "origin")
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
