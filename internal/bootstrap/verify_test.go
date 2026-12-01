package bootstrap_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/config"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/bootstrap"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

const verifyDir = "/workspace/doc"

// rawOrigin is an origin URL holding credentials, which no message may
// print.
const rawOrigin = "https://user:s3cret@tenant.atomic.storage/workspaces/w/projects/other/code"

// fakeSidecar is the bootstrap.Sidecar and bootstrap.WorkingCopy the Verify
// tests pass in. It records every call, in order, with its context's
// deadline (zero when it had none).
type fakeSidecar struct {
	version    bootstrap.SidecarVersion
	versionErr error
	root       string
	resolveErr error
	nilCopy    bool
	remotes    []repo.Remote
	remotesErr error
	views      repo.ViewList
	viewsErr   error

	mu        sync.Mutex
	calls     []string
	deadlines []time.Time
}

var (
	_ bootstrap.Sidecar     = (*fakeSidecar)(nil)
	_ bootstrap.WorkingCopy = (*fakeSidecar)(nil)

	// The sidecar client's resolved repository satisfies WorkingCopy as it
	// is, so app's adapter only has to wrap Version and Resolve.
	_ bootstrap.WorkingCopy = (*atomicrpc.Repo)(nil)
)

func newFakeSidecar(t *testing.T) *fakeSidecar {
	t.Helper()
	current := "main"
	views := viewList(view("draft", 0), view("main", 3))
	views.CurrentView = &current
	return &fakeSidecar{
		version: bootstrap.SidecarVersion{Implementation: "0.22.1", Protocol: 2},
		root:    verifyDir,
		remotes: []repo.Remote{
			{Name: "backup", URL: mustURL(t, otherURL)},
			{Name: "origin", URL: mustURL(t, projectURL), Default: true},
		},
		views: views,
	}
}

func (f *fakeSidecar) record(ctx context.Context, call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, _ := ctx.Deadline()
	f.calls = append(f.calls, call)
	f.deadlines = append(f.deadlines, d)
}

func (f *fakeSidecar) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeSidecar) Deadlines() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deadlines)
}

func (f *fakeSidecar) Version(ctx context.Context) (bootstrap.SidecarVersion, error) {
	f.record(ctx, "Version")
	return f.version, f.versionErr
}

func (f *fakeSidecar) Resolve(ctx context.Context, dir string) (bootstrap.WorkingCopy, error) {
	f.record(ctx, "Resolve "+dir)
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	if f.nilCopy {
		return nil, nil
	}
	return f, nil
}

func (f *fakeSidecar) Root() string { return f.root }

func (f *fakeSidecar) Remotes(ctx context.Context) ([]repo.Remote, error) {
	f.record(ctx, "Remotes")
	return f.remotes, f.remotesErr
}

func (f *fakeSidecar) Views(ctx context.Context) (repo.ViewList, error) {
	f.record(ctx, "Views")
	return f.views, f.viewsErr
}

func verifyWant(t *testing.T) bootstrap.Want {
	t.Helper()
	return bootstrap.Want{Project: mustURL(t, projectURL), Dir: verifyDir}
}

// allSteps is every call Verify makes, in order.
func allSteps() []string { return []string{"Version", "Resolve " + verifyDir, "Remotes", "Views"} }

// requirePlain checks that err is an error no setting can fix: errors.As
// finds no *config.Error in its chain.
func requirePlain(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var ce *config.Error
	require.False(t, errors.As(err, &ce), "a *config.Error is in the chain of %q", err)
	require.Empty(t, configNames(err))
}

// requireConfig checks that err is a *config.Error naming setting, and
// returns its message.
func requireConfig(t *testing.T, err error, setting string) string {
	t.Helper()
	require.Error(t, err)
	var ce *config.Error
	require.True(t, errors.As(err, &ce), "no *config.Error in the chain of %q", err)
	require.Equal(t, setting, ce.Name)
	require.Equal(t, []string{setting}, configNames(err))
	return ce.Err.Error()
}

func TestVerify_arguments(t *testing.T) {
	t.Parallel()

	t.Run("nil Sidecar is an error", func(t *testing.T) {
		t.Parallel()
		out, err := bootstrap.Verify(t.Context(), nil, verifyWant(t))
		requirePlain(t, err)
		require.Zero(t, out)
	})

	for _, tc := range []struct {
		name   string
		change func(*bootstrap.Want)
	}{
		{"empty Dir", func(w *bootstrap.Want) { w.Dir = "" }},
		{"relative Dir", func(w *bootstrap.Want) { w.Dir = "workspace/doc" }},
		{"zero Project", func(w *bootstrap.Want) { w.Project = repo.ProjectURL{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newFakeSidecar(t)
			w := verifyWant(t)
			tc.change(&w)
			out, err := bootstrap.Verify(t.Context(), s, w)
			requirePlain(t, err)
			require.Zero(t, out)
			require.Empty(t, s.Calls())
		})
	}
}

func TestVerify_success(t *testing.T) {
	t.Parallel()
	s := newFakeSidecar(t)
	out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
	require.NoError(t, err)

	require.Equal(t, allSteps(), s.Calls())
	require.False(t, out.Cloned)
	require.Equal(t, "main", out.View)
	require.Equal(t, s.views, out.Views)
	require.Empty(t, out.Warnings)
}

func TestVerify_ignoresViewAndRequestTimeout(t *testing.T) {
	t.Parallel()
	s := newFakeSidecar(t)
	w := verifyWant(t)
	w.View = "elsewhere"
	w.RequestTimeout = time.Nanosecond
	out, err := bootstrap.Verify(t.Context(), s, w)
	require.NoError(t, err)
	require.Equal(t, "main", out.View)
}

func TestVerify_deadline(t *testing.T) {
	t.Parallel()

	t.Run("it adds none", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		_, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		require.NoError(t, err)
		require.Equal(t, make([]time.Time, 4), s.Deadlines())
	})

	t.Run("every call carries the caller's, unchanged", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		deadline := time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
		ctx, cancel := context.WithDeadline(t.Context(), deadline)
		defer cancel()
		_, err := bootstrap.Verify(ctx, s, verifyWant(t))
		require.NoError(t, err)
		require.Equal(t, []time.Time{deadline, deadline, deadline, deadline}, s.Deadlines())
	})
}

func TestVerify_step1(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		version  bootstrap.SidecarVersion
		err      error
		warnings []string
	}{
		{name: "0.22.0 is tested", version: bootstrap.SidecarVersion{Implementation: "0.22.0", Protocol: 2}},
		{name: "0.22.17 is tested", version: bootstrap.SidecarVersion{Implementation: "0.22.17", Protocol: 2}},
		{
			name:     "an untested atomic",
			version:  bootstrap.SidecarVersion{Implementation: "0.23.0", Protocol: 2},
			warnings: []string{"atomic 0.23.0 is untested; this editor is tested with atomic 0.22.x"},
		},
		{
			name:     "a pre-release of 0.22",
			version:  bootstrap.SidecarVersion{Implementation: "0.22.2-rc.1", Protocol: 2},
			warnings: []string{"atomic 0.22.2-rc.1 is untested; this editor is tested with atomic 0.22.x"},
		},
		{
			name:     "0.2.2 isn't 0.22.x",
			version:  bootstrap.SidecarVersion{Implementation: "0.2.2", Protocol: 2},
			warnings: []string{"atomic 0.2.2 is untested; this editor is tested with atomic 0.22.x"},
		},
		{
			name:     "no version",
			version:  bootstrap.SidecarVersion{Protocol: 2},
			warnings: []string{"atomic (no version reported) is untested; this editor is tested with atomic 0.22.x"},
		},
		{
			name:     "an untested contract",
			version:  bootstrap.SidecarVersion{Implementation: "0.22.1", Protocol: 3},
			warnings: []string{"the sidecar speaks contract version 3; this editor is tested with contract version 2"},
		},
		{
			name:    "both untested",
			version: bootstrap.SidecarVersion{Implementation: "1.0.0", Protocol: 1},
			warnings: []string{
				"atomic 1.0.0 is untested; this editor is tested with atomic 0.22.x",
				"the sidecar speaks contract version 1; this editor is tested with contract version 2",
			},
		},
		{
			name:     "a failed call",
			err:      errors.New("couldn't dial\n  the sidecar"),
			warnings: []string{"couldn't read atomic's version (couldn't dial the sidecar); this editor is tested with atomic 0.22.x"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newFakeSidecar(t)
			s.version, s.versionErr = tc.version, tc.err
			out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
			require.NoError(t, err)
			require.Equal(t, allSteps(), s.Calls(), "verification continues")
			require.Equal(t, tc.warnings, out.Warnings)
			require.Equal(t, "main", out.View)
		})
	}
}

func TestVerify_step2(t *testing.T) {
	t.Parallel()

	t.Run("an exact root_path matches", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		s.root = verifyDir
		_, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		require.NoError(t, err)
	})

	t.Run("NotRepository names DOCEDIT_WORKDIR", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		cause := &repo.Error{Op: "resolve", Kind: repo.NotRepository, Message: "no repository"}
		s.resolveErr = cause
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		msg := requireConfig(t, err, "DOCEDIT_WORKDIR")
		require.Equal(t, "the sidecar found no Atomic working copy at "+verifyDir, msg)
		require.ErrorIs(t, err, cause)
		require.Zero(t, out)
		require.Equal(t, allSteps()[:2], s.Calls())
	})

	for _, tc := range []struct {
		name, root, found string
	}{
		{"a trailing-slash root_path", verifyDir + "/", `"/workspace/doc/"`},
		{"a parent root_path", "/workspace", `"/workspace"`},
		{"an empty root_path", "", `""`},
	} {
		t.Run(tc.name+" names DOCEDIT_WORKDIR", func(t *testing.T) {
			t.Parallel()
			s := newFakeSidecar(t)
			s.root = tc.root
			out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
			msg := requireConfig(t, err, "DOCEDIT_WORKDIR")
			require.Equal(t, "the sidecar resolved "+verifyDir+" to the Atomic working copy rooted at "+tc.found+"; DOCEDIT_WORKDIR must be the working copy's root", msg)
			require.Zero(t, out)
			require.Equal(t, allSteps()[:2], s.Calls())
		})
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"Unavailable", &repo.Error{Op: "resolve", Kind: repo.Unavailable}},
		{"Timeout", &repo.Error{Op: "resolve", Kind: repo.Timeout}},
		{"Internal", &repo.Error{Op: "resolve", Kind: repo.Internal}},
		{"a plain error", errors.New("boom")},
		{"context canceled", context.Canceled},
	} {
		t.Run(tc.name+" is plain", func(t *testing.T) {
			t.Parallel()
			s := newFakeSidecar(t)
			s.resolveErr = tc.err
			out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
			requirePlain(t, err)
			require.ErrorIs(t, err, tc.err)
			require.Contains(t, err.Error(), "couldn't resolve "+verifyDir+" through the sidecar")
			require.Zero(t, out)
			require.Equal(t, allSteps()[:2], s.Calls())
		})
	}

	t.Run("a nil working copy is plain", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		s.nilCopy = true
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		requirePlain(t, err)
		require.Zero(t, out)
		require.Equal(t, allSteps()[:2], s.Calls())
	})

	t.Run("a *config.Error from the sidecar isn't passed on", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		s.resolveErr = &config.Error{Name: "SOMETHING", Err: errors.New("bad")}
		_, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		requirePlain(t, err)
	})
}

func TestVerify_step3(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		remotes func(t *testing.T) []repo.Remote
		msg     string
	}{
		{
			name:    "no remotes",
			remotes: func(*testing.T) []repo.Remote { return []repo.Remote{} },
			msg:     verifyDir + " has no remote named origin; the editor pushes to origin, which must be " + projectURL,
		},
		{
			name: "no origin",
			remotes: func(t *testing.T) []repo.Remote {
				return []repo.Remote{{Name: "upstream", URL: mustURL(t, projectURL), Default: true}}
			},
			msg: verifyDir + " has no remote named origin; the editor pushes to origin, which must be " + projectURL,
		},
		{
			name: "origin is another project",
			remotes: func(t *testing.T) []repo.Remote {
				u, err := repo.ParseRemoteURL(rawOrigin)
				require.NoError(t, err)
				return []repo.Remote{{Name: "origin", URL: u}}
			},
			msg: "the remote origin of " + verifyDir + " is " + otherURL + ", not " + projectURL,
		},
		{
			name: "origin's URL is zero",
			remotes: func(*testing.T) []repo.Remote {
				return []repo.Remote{{Name: "origin"}}
			},
			msg: "the remote origin of " + verifyDir + " isn't an Atomic project URL; want " + projectURL,
		},
	} {
		t.Run(tc.name+" names DOCEDIT_PROJECT_URL", func(t *testing.T) {
			t.Parallel()
			s := newFakeSidecar(t)
			s.remotes = tc.remotes(t)
			out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
			msg := requireConfig(t, err, "DOCEDIT_PROJECT_URL")
			require.Equal(t, tc.msg, msg)
			require.Contains(t, msg, "origin")
			require.NotContains(t, err.Error(), "s3cret")
			require.NotContains(t, err.Error(), "user:")
			require.Zero(t, out)
			require.Equal(t, allSteps()[:3], s.Calls())
		})
	}

	t.Run("origin in another normalised form matches", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		u, err := repo.ParseRemoteURL("https://TENANT.atomic.storage/workspaces/w/projects/p")
		require.NoError(t, err)
		s.remotes = []repo.Remote{{Name: "origin", URL: u}}
		_, err = bootstrap.Verify(t.Context(), s, verifyWant(t))
		require.NoError(t, err)
		require.Equal(t, allSteps(), s.Calls())
	})

	t.Run("a failed call is plain", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		cause := &repo.Error{Op: "remotes", Kind: repo.NotRepository}
		s.remotesErr = cause
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		requirePlain(t, err)
		require.ErrorIs(t, err, cause)
		require.True(t, strings.HasPrefix(err.Error(), "couldn't list the remotes of "+verifyDir+": "))
		require.Zero(t, out)
		require.Equal(t, allSteps()[:3], s.Calls())
	})
}

func TestVerify_step4(t *testing.T) {
	t.Parallel()

	t.Run("the current view comes from the list", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		current := "draft"
		s.views.CurrentView = &current
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		require.NoError(t, err)
		require.Equal(t, "draft", out.View)
		require.Equal(t, s.views, out.Views)
		require.False(t, out.Cloned)
	})

	t.Run("a failed call is plain", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		cause := &repo.Error{Op: "views", Kind: repo.Internal}
		s.viewsErr = cause
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		requirePlain(t, err)
		require.ErrorIs(t, err, cause)
		require.Zero(t, out)
		require.Equal(t, allSteps(), s.Calls())
	})

	t.Run("no current view is plain", func(t *testing.T) {
		t.Parallel()
		s := newFakeSidecar(t)
		s.views.CurrentView = nil
		out, err := bootstrap.Verify(t.Context(), s, verifyWant(t))
		requirePlain(t, err)
		require.Zero(t, out)
	})
}
