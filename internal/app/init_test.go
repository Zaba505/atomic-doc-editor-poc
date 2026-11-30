package app_test

import (
	"io/fs"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock"
	"github.com/z5labs/bedrock/bedrocktest"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver/httpservertest"
	"github.com/z5labs/humus/humustest"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/app"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

const (
	// serviceProject is DOCEDIT_PROJECT_URL in every whole-service test,
	// and serviceRemote its normalised form, which origin points at.
	serviceProject = "https://tenant.atomic.storage/workspaces/w/projects/p"
	serviceRemote  = serviceProject + "/code"

	// serviceAddr is the default DOCEDIT_ADDR the app listens on.
	serviceAddr = "127.0.0.1:8443"
)

// serviceSeed seeds the Host's random source, so the session token is
// known: it is the first 32 bytes the source gives.
func serviceSeed() [32]byte { return [32]byte{'a', 't', 'o', 'm', 'i', 'c'} }

// serviceRun is one start of the whole app inside a synctest bubble.
type serviceRun struct {
	th     *humustest.Host
	script *atomicclitest.Script
	env    map[string]string
	start  time.Time
	addr   string // DOCEDIT_ADDR, or its default
	proc   *bedrocktest.Process
	status <-chan bedrock.ExitStatus
}

// serviceOptions change what startService starts.
type serviceOptions struct {
	// env is set over the base environment, and unset removed from it.
	env   map[string]string
	unset []string
	// before runs once the Host exists and before the app starts, to lay
	// out files or take a port.
	before func(th *humustest.Host)
	// steps is every atomic call the run expects, in order.
	steps func(th *humustest.Host) []atomicclitest.Step
	// host changes the app.Host before the app starts.
	host func(h *app.Host)
}

// startService builds the Host and the scripted atomic inside the calling
// synctest bubble, and starts the app on them with the options main uses.
// It is the whole-service helper the serving tests reuse.
func startService(t *testing.T, o serviceOptions) *serviceRun {
	t.Helper()
	start := time.Now() // the bubble's clock
	th := humustest.NewHost(t)

	files := th.Filesystem()
	require.NoError(t, files.MkdirAll(th.Path("bin"), 0o755))
	require.NoError(t, files.WriteFile(th.Path("bin/atomic"), []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, files.MkdirAll(th.Path("home"), 0o755))
	if o.before != nil {
		o.before(th)
	}

	var steps []atomicclitest.Step
	if o.steps != nil {
		steps = o.steps(th)
	}
	script := atomicclitest.New(steps...)

	host := app.Host{
		IPNetwork: th,
		Files:     th.Filesystem(),
		Roots:     app.OSRoots{},
		Programs:  script,
		Random:    rand.NewChaCha8(serviceSeed()),
		Now:       func() time.Time { return start },
	}
	if o.host != nil {
		o.host(&host)
	}

	env := map[string]string{
		"HOME":                  th.Path("home"),
		"DOCEDIT_ATOMIC":        th.Path("bin/atomic"),
		"DOCEDIT_PROJECT_URL":   serviceProject,
		"DOCEDIT_WORKDIR":       th.Path("work"),
		"ATOMIC_AGENT_IDENTITY": "injected",
	}
	maps.Copy(env, o.env)
	for _, name := range o.unset {
		delete(env, name)
	}

	addr := serviceAddr
	if a, ok := env["DOCEDIT_ADDR"]; ok {
		addr = a
	}

	proc, status := httpservertest.Start(t, host, app.Init,
		humustest.WithApp(humus.WithDrain(nil)),
		humustest.WithEnv(env),
	)
	return &serviceRun{th: th, script: script, env: env, start: start, addr: addr, proc: proc, status: status}
}

// exit waits for the app to exit on its own and returns its status.
func (r *serviceRun) exit(t *testing.T) bedrock.ExitStatus {
	t.Helper()
	return <-r.status
}

// listening waits until the app listens on its DOCEDIT_ADDR and has
// written its startup lines.
func (r *serviceRun) listening(t *testing.T) {
	t.Helper()
	<-r.th.Listening(r.addr)
	// Init writes the startup lines after it listens; once every goroutine
	// is blocked, the app is waiting in Accept and they are written.
	synctest.Wait()
	require.Contains(t, r.proc.Stderr(), "?token=")
}

// stop sends SIGTERM and requires a clean exit.
func (r *serviceRun) stop(t *testing.T) {
	t.Helper()
	r.proc.Signal(syscall.SIGTERM)
	st := <-r.status
	require.Equal(t, 0, st.Code(), "exit cause: %v", st.Cause())
}

// stderrLines is the app's stderr, one line each, every one of which must
// carry Init's prefix.
func (r *serviceRun) stderrLines(t *testing.T) []string {
	t.Helper()
	text := strings.TrimRight(r.proc.Stderr(), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for _, l := range lines {
		require.True(t, strings.HasPrefix(l, "atomic-doc-editor: "), "stderr line without the prefix: %q", l)
	}
	return lines
}

// done requires that every scripted atomic call was used, and no other.
func (r *serviceRun) done(t *testing.T) {
	t.Helper()
	require.NoError(t, r.script.Done())
}

// serviceToken is the token the seeded random source gives first, as it
// appears in the link.
func serviceToken(t *testing.T) string {
	t.Helper()
	token := make([]byte, 32)
	_, err := rand.NewChaCha8(serviceSeed()).Read(token)
	require.NoError(t, err)
	return web.TokenText(token)
}

// The scripted atomic calls, with the output atomic 0.22.1 gives.

func versionStep(out string) atomicclitest.Step {
	return atomicclitest.Step{
		Args:   []string{"--no-color", "--version"},
		Result: atomiccli.Result{Stdout: []byte(out + "\n")},
	}
}

func cloneStep(th *humustest.Host, do func(atomiccli.Cmd) error, res atomiccli.Result) atomicclitest.Step {
	return atomicclitest.Step{
		Args:   []string{"--no-color", "clone", "--view=dev", "--timeout=60", "--", serviceRemote, th.Path("work")},
		Result: res,
		Do:     do,
	}
}

func statusStep(th *humustest.Host) atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "status", "--json"},
		Result: atomiccli.Result{Stdout: []byte(`{
  "schema_version": 1,
  "repository_root": "` + th.Path("work") + `",
  "view": "dev",
  "state": "G3IPDFV4YS3KGK23ROF6IDLP5FSMAF7KHURMIHUUVM4FZNJ4BYXQ",
  "clean": true,
  "needs_reindex": false,
  "stale_index_count": 0,
  "entries": []
}
`)},
	}
}

func remotesStep() atomicclitest.Step {
	return atomicclitest.Step{
		Args:   []string{"--no-color", "remote", "--verbose"},
		Result: atomiccli.Result{Stdout: []byte("origin\t" + serviceRemote + " (default)\n")},
	}
}

func viewsStep(th *humustest.Host) atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "view", "list", "--json"},
		Result: atomiccli.Result{Stdout: []byte(`{
  "schema_version": 1,
  "source": "local",
  "repository_root": "` + th.Path("work") + `",
  "remote": null,
  "current_view": "dev",
  "views": [
    {
      "name": "dev",
      "current": true,
      "scope": "shared",
      "parent": null,
      "change_count": 2,
      "own_change_count": 2,
      "inherited_change_count": 0,
      "state": "G3IPDFV4YS3KGK23ROF6IDLP5FSMAF7KHURMIHUUVM4FZNJ4BYXQ",
      "set_id": null
    }
  ]
}
`)},
	}
}

func whoamiStep() atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "identity", "whoami", "--format=json"},
		Result: atomiccli.Result{Stdout: []byte(`{
  "email": "golden@example.invalid",
  "id": "DXIO4VAR7L74F6VFMWEGW7PU5VVZTB5Y476CI4BYCHBDJJD7YV2A",
  "name": "golden",
  "public_key": "6YEVDXH2AF5PXLK6VGTNDNJSSR3V3V6OG62FUFSWUO3ANDPHOQ5Q",
  "type": "user",
  "usage": "personal"
}
`)},
	}
}

func noWhoamiStep() atomicclitest.Step {
	return atomicclitest.Step{
		Args: []string{"--no-color", "identity", "whoami", "--format=json"},
		Result: atomiccli.Result{
			Stdout: []byte("\nCreate a new identity with: atomic identity new <name> --email <email>\nSet a default with: atomic identity default <name>\n"),
			Stderr: []byte("⚠ No default identity set\n"),
		},
	}
}

// writeFile writes name, relative to the Host's directory, creating its
// parent.
func writeFile(th *humustest.Host, name, data string) error {
	files := th.Filesystem()
	if err := files.MkdirAll(filepath.Dir(th.Path(name)), 0o755); err != nil {
		return err
	}
	return files.WriteFile(th.Path(name), []byte(data), 0o644)
}

// existingClone lays out a working copy that is already cloned.
func existingClone(t *testing.T) func(th *humustest.Host) {
	return func(th *humustest.Host) {
		require.NoError(t, writeFile(th, "work/.atomic/atomic.redb", "db"))
		require.NoError(t, writeFile(th, "work/README.md", "# p\n"))
	}
}

// verifySteps are the calls that verify an existing clone and check the
// default identity.
func verifySteps(th *humustest.Host) []atomicclitest.Step {
	return []atomicclitest.Step{statusStep(th), remotesStep(), viewsStep(th), whoamiStep()}
}

// cloneDo is a clone step's Do that leaves what a successful clone leaves.
func cloneDo(th *humustest.Host) func(atomiccli.Cmd) error {
	return func(atomiccli.Cmd) error {
		if err := writeFile(th, "work/.atomic/atomic.redb", "db"); err != nil {
			return err
		}
		return writeFile(th, "work/README.md", "# p\n")
	}
}

var fingerprint = regexp.MustCompile(`^atomic-doc-editor: the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 ([0-9A-F]{2}:){31}[0-9A-F]{2}, then proceed$`)

// requireStartupLines requires that stderr ends with exactly the two
// startup lines, and that the token appears in the link and nowhere else.
func requireStartupLines(t *testing.T, r *serviceRun, view string) {
	t.Helper()
	lines := r.stderrLines(t)
	require.GreaterOrEqual(t, len(lines), 2)
	token := serviceToken(t)
	require.Equal(t, "atomic-doc-editor: open https://"+r.addr+"/?token="+token+"  (project "+serviceRemote+", view "+view+")", lines[len(lines)-2])
	require.Regexp(t, fingerprint, lines[len(lines)-1])
	require.Equal(t, 1, strings.Count(r.proc.Stderr(), token), "the token appears outside the link")
}

func TestInitSettingsErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env:   map[string]string{"DOCEDIT_ADDR": "127.0.0.1:0"},
			unset: []string{"DOCEDIT_PROJECT_URL"},
		})
		st := r.exit(t)
		require.Equal(t, 78, st.Code(), "exit cause: %v", st.Cause())

		lines := r.stderrLines(t)
		require.True(t, slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "atomic-doc-editor: config DOCEDIT_PROJECT_URL:")
		}), "stderr: %s", r.proc.Stderr())
		require.True(t, slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "atomic-doc-editor: config DOCEDIT_ADDR:")
		}), "stderr: %s", r.proc.Stderr())
		for _, l := range lines {
			require.True(t, strings.HasPrefix(l, "atomic-doc-editor: config "), "not a config line: %q", l)
		}
		require.Empty(t, r.script.Calls())
		r.done(t)
	})
}

func TestInitHostError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			host: func(h *app.Host) { h.Random = nil },
		})
		st := r.exit(t)
		require.Equal(t, 1, st.Code(), "exit cause: %v", st.Cause())
		require.Equal(t, []string{"atomic-doc-editor: app: host is missing Random"}, r.stderrLines(t))
		require.Empty(t, r.script.Calls())
		r.done(t)
	})
}

func TestInitClonesOnStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append([]atomicclitest.Step{
					versionStep("atomic 0.22.1"),
					cloneStep(th, cloneDo(th), atomiccli.Result{Stdout: []byte("Cloning...\n")}),
				}, verifySteps(th)...)
			},
		})
		r.listening(t)

		calls := r.script.Calls()
		require.Len(t, calls, 6)
		clone := calls[1]
		require.Equal(t, []string{"--no-color", "clone", "--view=dev", "--timeout=60", "--", serviceRemote, r.th.Path("work")}, clone.Args)
		require.Equal(t, filepath.Dir(r.th.Path("work")), clone.Dir)
		for _, c := range calls[2:] {
			require.Equal(t, r.th.Path("work"), c.Dir, "%v", c.Args)
		}

		fi, err := r.th.Filesystem().Stat(r.th.Path("work/README.md"))
		require.NoError(t, err)
		require.True(t, fi.Mode().IsRegular())
		requireStartupLines(t, r, "dev")
		// The .git walk reaches above the Host's directory, which hosttest
		// refuses, so bootstrap warns; its warning is a startup line.
		lines := r.stderrLines(t)
		require.Len(t, lines, 3)
		require.Equal(t, "atomic-doc-editor: couldn't check above "+filepath.Dir(filepath.Dir(r.th.Path("work")))+" for .git", lines[0])

		r.stop(t)
		r.done(t)
	})
}

func TestInitChildProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
			},
		})
		r.listening(t)

		calls := r.script.Calls()
		require.NotEmpty(t, calls)
		for _, c := range calls {
			require.Equal(t, r.env["DOCEDIT_ATOMIC"], c.Path, "%v", c.Args)
			require.Contains(t, c.Env, "HOME="+r.th.Path("home"), "%v", c.Args)
			require.Contains(t, c.Env, "ATOMIC_NONINTERACTIVE=1", "%v", c.Args)
			for _, kv := range c.Env {
				require.False(t, strings.HasPrefix(kv, "ATOMIC_AGENT_IDENTITY="), "%v passes %s", c.Args, kv)
			}
		}
		require.Equal(t, []string{"--no-color", "--version"}, calls[0].Args)
		require.Equal(t, r.th.Path("home"), calls[0].Dir)

		r.stop(t)
		r.done(t)
	})
}

func TestInitExistingClone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
			},
		})
		r.listening(t)
		for _, c := range r.script.Calls() {
			require.NotEqual(t, "clone", c.Args[1], "an existing clone was cloned again")
		}
		requireStartupLines(t, r, "dev")
		r.stop(t)
		r.done(t)
	})
}

func TestInitFailedClone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return []atomicclitest.Step{
					versionStep("atomic 0.22.1"),
					cloneStep(th,
						func(atomiccli.Cmd) error {
							return th.Filesystem().MkdirAll(th.Path("work/.atomic"), 0o755)
						},
						atomiccli.Result{
							ExitCode: 4,
							Stderr:   []byte("✓ Repository initialized\n✗ Remote operation failed: Failed to connect: Failed to connect to remote: " + serviceRemote + "\n"),
						}),
				}
			},
		})
		st := r.exit(t)
		require.Equal(t, 1, st.Code(), "exit cause: %v", st.Cause())

		_, err := r.th.Filesystem().Stat(r.th.Path("work"))
		require.ErrorIs(t, err, fs.ErrNotExist)
		require.NotContains(t, r.proc.Stderr(), "?token=")
		require.NotEmpty(t, r.stderrLines(t))
		r.done(t)
	})
}

func TestInitPortTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: func(th *humustest.Host) {
				existingClone(t)(th)
				l, err := th.ListenTCP(t.Context(), "tcp", serviceAddr)
				require.NoError(t, err)
				t.Cleanup(func() { _ = l.Close() })
			},
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
			},
		})
		st := r.exit(t)
		require.Equal(t, 1, st.Code(), "exit cause: %v", st.Cause())
		require.NotContains(t, r.proc.Stderr(), "?token=")
		require.NotContains(t, r.proc.Stderr(), serviceToken(t))
		require.NotEmpty(t, r.stderrLines(t))
		r.done(t)
	})
}

func TestInitUnknownIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env:    map[string]string{"DOCEDIT_IDENTITY": "alice"},
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return []atomicclitest.Step{
					versionStep("atomic 0.22.1"),
					statusStep(th), remotesStep(), viewsStep(th),
					{
						Args: []string{"--no-color", "identity", "show", "--format=json", "--", "alice"},
						Result: atomiccli.Result{
							ExitCode: 3,
							Stderr:   []byte("✗ Identity not found: 'alice'\n\nHint: Run 'atomic identity list' to see available identities, or 'atomic identity new <name>' to create one.\n"),
						},
					},
				}
			},
		})
		st := r.exit(t)
		require.Equal(t, 78, st.Code(), "exit cause: %v", st.Cause())
		lines := r.stderrLines(t)
		require.True(t, slices.ContainsFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "atomic-doc-editor: config DOCEDIT_IDENTITY:")
		}), "stderr: %s", r.proc.Stderr())
		require.NotContains(t, r.proc.Stderr(), "?token=")
		require.Equal(t, []string{"atomic-doc-editor: config DOCEDIT_IDENTITY: atomic has no identity of that name; run `atomic identity list` to see the identities there are: repo: Atomic identity not found: repo: identity show: IdentityMissing (exit 3)"}, lines)
		r.done(t)
	})
}

func TestInitWarnings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: existingClone(t),
			steps: func(th *humustest.Host) []atomicclitest.Step {
				return []atomicclitest.Step{
					versionStep("atomic 0.23.0"),
					statusStep(th), remotesStep(), viewsStep(th),
					noWhoamiStep(),
				}
			},
		})
		r.listening(t)
		requireStartupLines(t, r, "dev")

		lines := r.stderrLines(t)
		require.Len(t, lines, 4)
		require.Equal(t, "atomic-doc-editor: atomic 0.23.0 is untested; this editor is tested with atomic 0.22.x", lines[0])
		require.Equal(t, "atomic-doc-editor: No Atomic identity: recording and pushing are disabled. Create one with `atomic identity new <name> --email <email> --set-default` and register it with `atomic identity register https://atomic.storage`.", lines[1])

		r.stop(t)
		r.done(t)
	})
}

func TestInitLinkNamesTheConfiguredAddr(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"127.0.0.1:8443", "localhost:8443", "[::1]:8443"} {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := startService(t, serviceOptions{
					env:    map[string]string{"DOCEDIT_ADDR": addr},
					before: existingClone(t),
					steps: func(th *humustest.Host) []atomicclitest.Step {
						return append([]atomicclitest.Step{versionStep("atomic 0.22.1")}, verifySteps(th)...)
					},
				})
				r.listening(t)
				requireStartupLines(t, r, "dev")
				r.stop(t)
				r.done(t)
			})
		})
	}
}
