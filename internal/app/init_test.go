package app_test

import (
	"context"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	"google.golang.org/protobuf/proto"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/app"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
)

const (
	// serviceRemote is origin's URL in every whole-service test, in its
	// normalised form: the project the editor shows.
	serviceRemote = "https://tenant.atomic.storage/workspaces/w/projects/p/code"

	// serviceAddr is the default DOCEDIT_ADDR the app listens on.
	serviceAddr = "127.0.0.1:8443"

	// readme is README.md in the working copy when the app starts, as it was
	// last recorded.
	readme = "# p\n"
)

// serviceSeed seeds the Host's random source, so the session token is
// known: it is the first 32 bytes the source gives.
func serviceSeed() [32]byte { return [32]byte{'a', 't', 'o', 'm', 'i', 'c'} }

// serviceRun is one start of the whole app inside a synctest bubble.
type serviceRun struct {
	th       *humustest.Host
	sidecar  *fakeSidecar
	dialer   *bufDialer
	conns    *connTracker
	env      map[string]string
	start    time.Time
	addr     string // DOCEDIT_ADDR, or its default
	linkAddr string // the host:port the link names
	proc     *bedrocktest.Process
	status   <-chan bedrock.ExitStatus
	sleeps   *sleeper
	roots    *rootTracker
}

// sleeper is the Host's Sleep in the whole-service tests: it returns at
// once, and records every pause it was asked for.
type sleeper struct {
	mu     sync.Mutex
	pauses []time.Duration
}

func (s *sleeper) Sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.pauses = append(s.pauses, d)
	s.mu.Unlock()
	return ctx.Err()
}

// Pauses is every pause asked for so far.
func (s *sleeper) Pauses() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pauses)
}

// rootTracker is the Host's Roots: it opens roots on the real filesystem,
// inside the test's directory, and keeps each one, so a test can see what
// was opened and whether it was closed.
type rootTracker struct {
	mu    sync.Mutex
	roots []*os.Root
}

func (r *rootTracker) OpenRoot(dir string) (*os.Root, error) {
	root, err := app.OSRoots{}.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.roots = append(r.roots, root)
	r.mu.Unlock()
	return root, nil
}

// Opened is every root opened so far.
func (r *rootTracker) Opened() []*os.Root {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.roots)
}

// serviceOptions change what startService starts.
type serviceOptions struct {
	// env is set over the base environment, and unset removed from it.
	env   map[string]string
	unset []string
	// before runs once the Host exists and before the app starts, to lay
	// out files or take a port.
	before func(th *humustest.Host)
	// sidecar changes the fake sidecar before it starts.
	sidecar func(th *humustest.Host, f *fakeSidecar)
	// host changes the app.Host before the app starts.
	host func(h *app.Host)
}

// startService builds the Host, the working copy and a fake sidecar served
// over bufconn inside the calling synctest bubble, and starts the app on
// them with the options main uses. It is the whole-service helper the
// serving tests reuse.
func startService(t *testing.T, o serviceOptions) *serviceRun {
	t.Helper()
	start := time.Now() // the bubble's clock
	th := humustest.NewHost(t)

	files := th.Filesystem()
	require.NoError(t, files.MkdirAll(th.Path("work"), 0o755))
	require.NoError(t, files.WriteFile(th.Path("work/README.md"), []byte(readme), 0o644))
	if o.before != nil {
		o.before(th)
	}

	sidecar := &fakeSidecar{
		root:           th.Path("work"),
		readme:         func() ([]byte, error) { return files.ReadFile(th.Path("work/README.md")) },
		implementation: "0.22.1",
		recorded:       []byte(readme),
	}
	if o.sidecar != nil {
		o.sidecar(th, sidecar)
	}
	dialer := sidecar.serve(t)
	conns := &connTracker{dialer: dialer}
	sleeps := &sleeper{}
	roots := &rootTracker{}

	host := app.Host{
		IPNetwork: th,
		Files:     th.Filesystem(),
		Roots:     roots,
		Sockets:   conns,
		Random:    rand.NewChaCha8(serviceSeed()),
		Now:       func() time.Time { return start },
		Sleep:     sleeps.Sleep,
	}
	if o.host != nil {
		o.host(&host)
	}

	env := map[string]string{
		"DOCEDIT_ATOMICD_SOCKET": serviceSocket,
		"DOCEDIT_WORKDIR":        th.Path("work"),
	}
	maps.Copy(env, o.env)
	for _, name := range o.unset {
		delete(env, name)
	}

	addr := serviceAddr
	if a, ok := env["DOCEDIT_ADDR"]; ok {
		addr = a
	}
	linkAddr := addr
	if host, port, err := net.SplitHostPort(addr); err == nil && (host == "0.0.0.0" || host == "::") {
		linkAddr = "127.0.0.1:" + port
	}

	proc, status := httpservertest.Start(t, host, app.Init,
		humustest.WithApp(humus.WithDrain(nil)),
		humustest.WithEnv(env),
	)
	return &serviceRun{
		th: th, sidecar: sidecar, dialer: dialer, conns: conns, env: env, start: start,
		addr: addr, linkAddr: linkAddr, proc: proc, status: status,
		sleeps: sleeps, roots: roots,
	}
}

// connTracker is the Host's Sockets: it dials through the bufconn dialer
// and keeps every connection it made, so a test can see that each was
// closed.
type connTracker struct {
	dialer *bufDialer

	mu    sync.Mutex
	conns []*trackedConn
}

func (c *connTracker) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	conn, err := c.dialer.DialUnix(ctx, path)
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: conn}
	c.mu.Lock()
	c.conns = append(c.conns, tc)
	c.mu.Unlock()
	return tc, nil
}

// open is the number of connections made and not yet closed, and made the
// number made.
func (c *connTracker) counts() (made, open int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, tc := range c.conns {
		if !tc.isClosed() {
			open++
		}
	}
	return len(c.conns), open
}

// trackedConn records whether it was closed. It embeds net.Conn
// deliberately: it is that connection, with Close observed.
type trackedConn struct {
	net.Conn

	mu     sync.Mutex
	closed bool
}

func (c *trackedConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *trackedConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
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

// requireSocket requires that every dial was of DOCEDIT_ATOMICD_SOCKET.
func (r *serviceRun) requireSocket(t *testing.T) {
	t.Helper()
	for _, p := range r.dialer.Paths() {
		require.Equal(t, serviceSocket, p)
	}
}

// requireClosed requires that every connection to the sidecar the app made
// has been closed, and that it made at least one.
func (r *serviceRun) requireClosed(t *testing.T) {
	t.Helper()
	synctest.Wait()
	made, open := r.conns.counts()
	require.NotZero(t, made, "the app never connected to the sidecar")
	require.Zero(t, open, "connections to the sidecar left open")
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

var fingerprint = regexp.MustCompile(`^atomic-doc-editor: the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 ([0-9A-F]{2}:){31}[0-9A-F]{2}, then proceed$`)

// requireStartupLines requires that stderr ends with exactly the two
// startup lines of editing mode, and that the token appears in the link and
// nowhere else.
func requireStartupLines(t *testing.T, r *serviceRun, view string) {
	t.Helper()
	requireLink(t, r, "project "+serviceRemote+", view "+view)
}

// requireLink requires that stderr ends with exactly the two startup lines,
// the link ending with mode in parentheses and the fingerprint, and that
// the token appears in the link and nowhere else.
func requireLink(t *testing.T, r *serviceRun, mode string) {
	t.Helper()
	lines := r.stderrLines(t)
	require.GreaterOrEqual(t, len(lines), 2)
	token := serviceToken(t)
	require.Equal(t, "atomic-doc-editor: open https://"+r.linkAddr+"/?token="+token+"  ("+mode+")", lines[len(lines)-2])
	require.Regexp(t, fingerprint, lines[len(lines)-1])
	require.Equal(t, 1, strings.Count(r.proc.Stderr(), token), "the token appears outside the link")
}

// requireFailedStart requires that the app exited with code without
// listening, and that one of its lines starts with prefix.
func requireFailedStart(t *testing.T, r *serviceRun, code int, prefix string) {
	t.Helper()
	st := r.exit(t)
	require.Equal(t, code, st.Code(), "exit cause: %v", st.Cause())
	lines := r.stderrLines(t)
	require.True(t, slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, prefix)
	}), "no line starts %q; stderr: %s", prefix, r.proc.Stderr())
	require.NotContains(t, r.proc.Stderr(), "?token=")
	require.NotContains(t, r.proc.Stderr(), serviceToken(t))
}

func TestInitSettingsErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env:   map[string]string{"DOCEDIT_ADDR": "127.0.0.1:0", "DOCEDIT_SIDECAR_WAIT": "0s"},
			unset: []string{"DOCEDIT_ATOMICD_SOCKET"},
		})
		st := r.exit(t)
		require.Equal(t, 78, st.Code(), "exit cause: %v", st.Cause())

		lines := r.stderrLines(t)
		for _, name := range []string{"DOCEDIT_SIDECAR_WAIT", "DOCEDIT_ADDR", "DOCEDIT_ATOMICD_SOCKET"} {
			require.True(t, slices.ContainsFunc(lines, func(l string) bool {
				return strings.HasPrefix(l, "atomic-doc-editor: config "+name+":")
			}), "no line names %s; stderr: %s", name, r.proc.Stderr())
		}
		for _, l := range lines {
			require.True(t, strings.HasPrefix(l, "atomic-doc-editor: config "), "not a config line: %q", l)
		}
		require.Empty(t, r.sidecar.Calls())
		require.Empty(t, r.dialer.Paths())
	})
}

func TestInitHostError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			host: func(h *app.Host) { h.Random, h.Sockets = nil, nil },
		})
		st := r.exit(t)
		require.Equal(t, 1, st.Code(), "exit cause: %v", st.Cause())
		require.Equal(t, []string{"atomic-doc-editor: app: host is missing Sockets, Random"}, r.stderrLines(t))
		require.Empty(t, r.sidecar.Calls())
	})
}

// TestInitStarts is a successful start: Init verifies the working copy
// through the sidecar on DOCEDIT_ATOMICD_SOCKET, listens, prints the link,
// and closes the connection when the service stops.
func TestInitStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{})
		r.listening(t)

		require.Equal(t, startupMethods(), r.sidecar.Methods())
		resolve := r.sidecar.Calls()[2].req.(*atomicpb.ResolveRepositoryRequest)
		require.True(t, proto.Equal(&atomicpb.ResolveRepositoryRequest{Path: r.th.Path("work")}, resolve), "sent %v", resolve)
		r.requireSocket(t)
		requireStartupLines(t, r, "dev")
		require.Len(t, r.stderrLines(t), 2, "a tested sidecar starts without a warning")

		require.Empty(t, r.sleeps.Pauses(), "a sidecar that answers at once needs no pause")

		made, open := r.conns.counts()
		require.NotZero(t, made)
		require.Equal(t, made, open, "the connection is closed before the service stops")

		roots := r.roots.Opened()
		require.Len(t, roots, 1)
		r.stop(t)
		r.requireClosed(t)
		requireRootClosed(t, roots[0])
	})
}

// requireRootClosed requires that root was closed.
func requireRootClosed(t *testing.T, root *os.Root) {
	t.Helper()
	_, err := root.Stat(".")
	require.ErrorIs(t, err, os.ErrClosed)
}

// TestInitVerifyConfigErrors is every exit-78 case of bootstrap.Verify,
// through the whole app: each names DOCEDIT_WORKDIR, and nothing listens.
func TestInitVerifyConfigErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sidecar func(th *humustest.Host, f *fakeSidecar)
	}{
		{"not a working copy", func(th *humustest.Host, f *fakeSidecar) {
			f.root = th.Path("elsewhere")
			f.workingCopy = th.Path("work")
		}},
		{"not the working copy's root", func(th *humustest.Host, f *fakeSidecar) {
			f.resolveRoot = filepath.Dir(th.Path("work"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := startService(t, serviceOptions{sidecar: tc.sidecar})
				requireFailedStart(t, r, 78, "atomic-doc-editor: config DOCEDIT_WORKDIR: ")
				r.requireClosed(t)
				require.Empty(t, r.roots.Opened())
			})
		})
	}
}

// TestInitVerifyOriginErrors is a working copy whose origin is missing or
// isn't a project URL: Init names the remote, not a setting, and exits 1.
func TestInitVerifyOriginErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		remotes []*atomicpb.RemoteInfo
		prefix  string
	}{
		{"origin isn't a project URL", []*atomicpb.RemoteInfo{{Name: "origin", Url: "https://example.com/elsewhere", Default: true}}, "the remote origin of "},
		{"no remote named origin", []*atomicpb.RemoteInfo{{Name: "upstream", Url: serviceRemote, Default: true}}, ""},
		{"no remotes at all", []*atomicpb.RemoteInfo{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := startService(t, serviceOptions{sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.remotes = tc.remotes }})
				prefix := tc.prefix
				if prefix == "" {
					prefix = r.th.Path("work") + " has no remote named origin"
				}
				requireFailedStart(t, r, 1, "atomic-doc-editor: "+prefix)
				require.NotContains(t, r.proc.Stderr(), "DOCEDIT_")
				r.requireClosed(t)
			})
		})
	}
}

// TestInitShowsOriginsProject is a working copy of any project: the link
// names origin's, whatever it is.
func TestInitShowsOriginsProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const other = "https://tenant.atomic.storage/workspaces/w/projects/other/code"
		r := startService(t, serviceOptions{sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.origin = other }})
		r.listening(t)
		requireLink(t, r, "project "+other+", view dev")
		r.stop(t)
	})
}

// TestInitUnreachableSidecar is a sidecar that can't be dialled: Init tries
// once, then once more after each one-second pause DOCEDIT_SIDECAR_WAIT
// allows, names DOCEDIT_ATOMICD_SOCKET, says the sidecar isn't answering,
// and exits 1.
func TestInitUnreachableSidecar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			env:  map[string]string{"DOCEDIT_SIDECAR_WAIT": "3s"},
			host: func(h *app.Host) { h.Sockets = failingDialer{} },
		})
		requireFailedStart(t, r, 1, "atomic-doc-editor: the sidecar isn't answering on DOCEDIT_ATOMICD_SOCKET ("+serviceSocket+") after DOCEDIT_SIDECAR_WAIT (3s); check that atomicd is running: ")
		require.Empty(t, r.sidecar.Calls())
		require.Equal(t, []time.Duration{time.Second, time.Second, time.Second}, r.sleeps.Pauses())
	})
}

func TestInitPortTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			before: func(th *humustest.Host) {
				l, err := th.ListenTCP(t.Context(), "tcp", serviceAddr)
				require.NoError(t, err)
				t.Cleanup(func() { _ = l.Close() })
			},
		})
		requireFailedStart(t, r, 1, "atomic-doc-editor: couldn't listen on "+serviceAddr+": ")
		r.requireClosed(t)
	})
}

// TestInitWarnings is Verify's version warning, printed as a startup line
// before the link.
func TestInitWarnings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{
			sidecar: func(_ *humustest.Host, f *fakeSidecar) { f.implementation = "0.23.0" },
		})
		r.listening(t)
		requireStartupLines(t, r, "dev")

		lines := r.stderrLines(t)
		require.Len(t, lines, 3)
		require.Equal(t, "atomic-doc-editor: atomic 0.23.0 is untested; this editor is tested with atomic 0.22.x", lines[0])
		require.NotContains(t, r.proc.Stderr(), "identity")

		r.stop(t)
	})
}

func TestInitLinkNamesTheConfiguredAddr(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		addr  string
		allow string // DOCEDIT_ALLOW_UNSPECIFIED_ADDR, unset when ""
	}{
		{"127.0.0.1:8443", ""},
		{"localhost:8443", ""},
		{"[::1]:8443", ""},
		{"127.0.0.1:8443", "true"},
		{"0.0.0.0:8443", "true"},
		{"[::]:8443", "true"},
	} {
		t.Run(tc.addr+" "+tc.allow, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				env := map[string]string{"DOCEDIT_ADDR": tc.addr}
				if tc.allow != "" {
					env["DOCEDIT_ALLOW_UNSPECIFIED_ADDR"] = tc.allow
				}
				r := startService(t, serviceOptions{env: env})
				r.listening(t)
				requireStartupLines(t, r, "dev")
				r.stop(t)
			})
		})
	}
}

// TestInitRefusesTheUnspecifiedAddr is 0.0.0.0 without
// DOCEDIT_ALLOW_UNSPECIFIED_ADDR: a config error, as before.
func TestInitRefusesTheUnspecifiedAddr(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startService(t, serviceOptions{env: map[string]string{"DOCEDIT_ADDR": "0.0.0.0:8443"}})
		requireFailedStart(t, r, 78, "atomic-doc-editor: config DOCEDIT_ADDR: ")
		require.Empty(t, r.sidecar.Calls())
	})
}
