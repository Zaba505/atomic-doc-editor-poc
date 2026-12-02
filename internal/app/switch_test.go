package app_test

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/humus/humustest"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
)

// setupModeLink is the end of the link in setup mode.
const setupModeLink = "setup: pick a project"

// TestInitIgnoresProjectURL is a stack that still sets DOCEDIT_PROJECT_URL,
// to a value that doesn't parse: the editor doesn't read it, and starts.
func TestInitIgnoresProjectURL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env: map[string]string{"DOCEDIT_PROJECT_URL": "not a project URL"},
		})
		r.listening(t)
		requireStartupLines(t, r, "dev")
		r.stop(t)
	})
}

// TestInitWaitsForSidecar is a sidecar that answers on the third try: Init
// pauses one second, through Host.Sleep, after each of the first two, and
// starts.
func TestInitWaitsForSidecar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.unavailable = 2 },
		})
		r.listening(t)
		require.Equal(t, append([]string{"GetSetupState", "GetSetupState"}, startupMethods()...), r.sidecar.Methods())
		require.Equal(t, []time.Duration{time.Second, time.Second}, r.sleeps.Pauses())
		requireStartupLines(t, r, "dev")
		r.stop(t)
	})
}

// TestInitSidecarNeverAnswers is a sidecar that never answers: Init tries
// once, and once more after each of the DOCEDIT_SIDECAR_WAIT seconds, then
// stops, naming DOCEDIT_ATOMICD_SOCKET.
func TestInitSidecarNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env:     map[string]string{"DOCEDIT_SIDECAR_WAIT": "5s"},
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.unavailable = 1 << 20 },
		})
		requireFailedStart(t, r, 1, "atomic-doc-editor: the sidecar isn't answering on DOCEDIT_ATOMICD_SOCKET ("+serviceSocket+") after DOCEDIT_SIDECAR_WAIT (5s); check that atomicd is running: ")
		require.Equal(t, 6, r.sidecar.count("GetSetupState"))
		require.Equal(t, []string{"GetSetupState"}, uniq(r.sidecar.Methods()))
		require.Len(t, r.sleeps.Pauses(), 5)
		for _, d := range r.sleeps.Pauses() {
			require.Equal(t, time.Second, d)
		}
		r.requireClosed(t)

		// The default allows 60 one-second pauses.
		r = startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.unavailable = 1 << 20 },
		})
		requireFailedStart(t, r, 1, "atomic-doc-editor: the sidecar isn't answering on DOCEDIT_ATOMICD_SOCKET ("+serviceSocket+") after DOCEDIT_SIDECAR_WAIT (1m0s); ")
		require.Equal(t, 61, r.sidecar.count("GetSetupState"))
		require.Len(t, r.sleeps.Pauses(), 60)
	})
}

// uniq is s without its repeats, in order of first appearance.
func uniq(s []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// TestInitWorkingCopyMismatch is a sidecar whose working copy isn't
// DOCEDIT_WORKDIR: Init stops with exit status 78, naming DOCEDIT_WORKDIR,
// whatever the phase, before it opens anything.
func TestInitWorkingCopyMismatch(t *testing.T) {
	t.Parallel()
	for _, phase := range []setuppb.Phase{setuppb.Phase_PHASE_UNCONFIGURED, setuppb.Phase_PHASE_CLONING, setuppb.Phase_PHASE_READY} {
		t.Run(phase.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := startService(t, serviceOptions{
					sidecar: func(_ *humustest.Host, f *fakeSidecar) {
						f.workingCopy = "/workspace/project"
						f.phase = phase
					},
				})
				requireFailedStart(t, r, 78, "atomic-doc-editor: config DOCEDIT_WORKDIR: ")
				require.Contains(t, r.proc.Stderr(), `"/workspace/project"`)
				require.Equal(t, []string{"GetSetupState"}, r.sidecar.Methods())
				require.Empty(t, r.roots.Opened())
				r.requireClosed(t)
			})
		})
	}
}

// TestInitSetupMode is a start in UNCONFIGURED or CLONING: nothing under
// DOCEDIT_WORKDIR is opened, and it may not exist; the link ends
// "(setup: pick a project)"; and the editor's routes send the browser to
// /setup, or answer 409.
func TestInitSetupMode(t *testing.T) {
	t.Parallel()
	for _, phase := range []setuppb.Phase{setuppb.Phase_PHASE_UNCONFIGURED, setuppb.Phase_PHASE_CLONING} {
		t.Run(phase.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := startService(t, serviceOptions{
					env: map[string]string{"DOCEDIT_WORKDIR": "/nonexistent/work"},
					sidecar: func(_ *humustest.Host, f *fakeSidecar) {
						f.root = "/nonexistent/work"
						f.phase = phase
					},
				})
				r.listening(t)
				requireLink(t, r, setupModeLink)
				require.Equal(t, []string{"GetSetupState"}, r.sidecar.Methods())
				require.Empty(t, r.roots.Opened())

				s := connect(t, r)
				s.login()
				for _, target := range []string{"/", "/files/README.md", "/tree", "/changes", "/views", "/push"} {
					resp, body := s.get(t, target, false)
					require.Equal(t, http.StatusSeeOther, resp.StatusCode, "%s: %s", target, body)
					require.Equal(t, "/setup", resp.Header.Get("Location"), target)
				}
				for _, c := range []struct{ method, target string }{
					{http.MethodPost, "/changes"},
					{http.MethodPut, "/files/README.md"},
					{http.MethodPost, "/push"},
					{http.MethodPut, "/views/current"},
				} {
					req, err := http.NewRequestWithContext(t.Context(), c.method, s.url(c.target), nil)
					require.NoError(t, err)
					req.Header.Set("HX-Request", "true")
					resp, body := s.do(t, req)
					require.Equal(t, http.StatusConflict, resp.StatusCode, c.method+" "+c.target)
					require.Contains(t, body, "setup isn&#39;t finished", c.method+" "+c.target)
				}

				resp, body := s.get(t, "/setup", false)
				require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
				require.Contains(t, body, `<main id="setup">`)

				// Nothing reached the repository methods, and nothing under
				// DOCEDIT_WORKDIR was opened.
				require.NotContains(t, r.sidecar.Methods(), "ResolveRepository")
				require.Empty(t, r.roots.Opened())
				r.stop(t)
				r.requireClosed(t)
			})
		})
	}
}

// pollResult is one poll's answer, sent back to the test's goroutine.
type pollResult struct {
	status   int
	redirect string
	err      error
}

// TestSwitch is a start in CLONING whose clone finishes: concurrent polls of
// /setup/status run the switch once, the session made in setup mode carries
// over to the editor, /setup then sends the browser to the editor, and the
// working copy's root the switch opened is closed when the app stops.
func TestSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.phase = setuppb.Phase_PHASE_CLONING },
		})
		r.listening(t)
		requireLink(t, r, setupModeLink)

		// Log in with ?token= in setup mode.
		s := connect(t, r)
		s.login()
		resp, body := s.get(t, "/setup/status", true)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Contains(t, body, `hx-trigger="every 2s"`)
		require.Empty(t, r.roots.Opened())

		// The clone finishes.
		r.sidecar.setPhase(setuppb.Phase_PHASE_READY)

		const polls = 8
		results := make(chan pollResult, polls)
		for range polls {
			go func() {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.url("/setup/status"), nil)
				if err != nil {
					results <- pollResult{err: err}
					return
				}
				req.Header.Set("HX-Request", "true")
				req.AddCookie(s.cookie)
				resp, err := s.client.Do(req)
				if err != nil {
					results <- pollResult{err: err}
					return
				}
				results <- pollResult{status: resp.StatusCode, redirect: resp.Header.Get("HX-Redirect"), err: resp.Body.Close()}
			}()
		}
		for range polls {
			res := <-results
			require.NoError(t, res.err)
			require.Equal(t, http.StatusOK, res.status)
			require.Equal(t, "/", res.redirect)
		}
		require.Equal(t, 1, r.sidecar.count("ResolveRepository"), "the switch ran more than once")
		require.Len(t, r.roots.Opened(), 1)

		// The same cookie gets the editor's page.
		resp, body = s.get(t, "/", false)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Contains(t, body, serviceRemote)
		require.Contains(t, body, `<div id="banner">`)

		// Setup is finished: /setup sends the browser to the editor.
		resp, _ = s.get(t, "/setup", false)
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		require.Equal(t, "/", resp.Header.Get("Location"))
		require.Equal(t, 1, r.sidecar.count("ResolveRepository"))

		root := r.roots.Opened()[0]
		r.stop(t)
		r.requireClosed(t)
		requireRootClosed(t, root)
	})
}

// TestSwitchFailureRetries is a clone that finishes with a working copy
// Verify refuses: the poll shows the message, setup mode stays in place, and
// the next poll tries again and switches once the working copy is fixed.
func TestSwitchFailureRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) {
				f.phase = setuppb.Phase_PHASE_CLONING
				f.remotes = []*atomicpb.RemoteInfo{}
			},
		})
		r.listening(t)
		s := connect(t, r)
		s.login()

		r.sidecar.setPhase(setuppb.Phase_PHASE_READY)
		resp, body := s.get(t, "/setup/status", true)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Empty(t, resp.Header.Get("HX-Redirect"))
		require.Contains(t, body, "has no remote named origin")
		require.Contains(t, body, `hx-trigger="every 2s"`)
		require.Equal(t, 1, r.sidecar.count("ResolveRepository"))
		require.Empty(t, r.roots.Opened(), "a failed switch left the working copy open")

		// Still setup mode.
		resp, _ = s.get(t, "/", false)
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		require.Equal(t, "/setup", resp.Header.Get("Location"))

		// The next poll tries again.
		r.sidecar.setRemotes(nil)
		resp, body = s.get(t, "/setup/status", true)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
		require.Equal(t, "/", resp.Header.Get("HX-Redirect"))
		require.Equal(t, 2, r.sidecar.count("ResolveRepository"))

		resp, body = s.get(t, "/", false)
		require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)

		root := r.roots.Opened()[0]
		r.stop(t)
		requireRootClosed(t, root)
	})
}
