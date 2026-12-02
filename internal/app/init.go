package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/bootstrap"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/selfsigned"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

const (
	// linePrefix starts every line Init writes to stderr.
	linePrefix = "atomic-doc-editor: "

	// maxEntries bounds the file browser's listing.
	maxEntries = 20000

	// lockWait is how long a request waits for the working copy (D14).
	lockWait = 5 * time.Second

	// tokenBytes is the length of the per-run session token (§8.1).
	tokenBytes = 32
)

// Init builds the editor on h and returns its one Service, the HTTPS server
// (design §6, sidecar design §12.8). It runs every startup step in order and
// returns at the first error: the settings, the connection to the sidecar,
// the wait for the sidecar to answer, the check that the sidecar's working
// copy is DOCEDIT_WORKDIR, the session token and the certificate. Then:
//
//   - when the sidecar is Ready, it verifies the working copy through it
//     (sidecar design §4.5), opens it and serves the editor: editing mode;
//   - otherwise it opens nothing under DOCEDIT_WORKDIR, which need not exist
//     yet, and serves the setup pages: setup mode. Once a poll of the setup
//     pages sees the sidecar Ready, the switch verifies and opens the working
//     copy and serves the editor from then on, without a restart.
//
// The connection to the sidecar, and whatever the switch opens, are closed
// when the service stops, or when Init fails after making them.
//
// Every line Init writes goes to s.Process.Stderr and starts with
// "atomic-doc-editor: ". A warning is one line as it arises. An error is
// written once before it is returned, one line per line of its text, so a
// joined settings error is one "config NAME: ..." line per problem. Only
// once the Service is listening does Init write the link that carries the
// session token, and the certificate's fingerprint.
//
// An error a setting can fix has a *config.Error in its chain, so humus exits
// 78; every other error exits 1.
func Init(ctx context.Context, s *humus.Setup, h Host) ([]humus.Service, error) {
	out := s.Process.Stderr
	svc, err := initService(ctx, s, h, out)
	if err != nil {
		writeLines(out, err.Error())
		return nil, err
	}
	return []humus.Service{svc}, nil
}

func initService(ctx context.Context, s *humus.Setup, h Host, out io.Writer) (humus.Service, error) {
	// Step 1.
	if err := h.check(); err != nil {
		return nil, err
	}

	// Step 2.
	settings, err := ReadSettings(ctx, s.Process.Environment, h.Files)
	if err != nil {
		return nil, err
	}

	// Step 3. Dial connects on the first call, so nothing has reached the
	// sidecar yet.
	conn, err := atomicrpc.Dial(h.Sockets, settings.Socket)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the connection to the sidecar: %w", err)
	}
	s.OnStop(func(context.Context) error { return conn.Close() })
	client, err := atomicrpc.New(conn, h.Random)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the sidecar's client: %w", err)
	}

	// Step 4.
	state, err := waitForSidecar(ctx, client, h.Sleep, settings)
	if err != nil {
		return nil, err
	}

	// Step 5 (sidecar design §12.7).
	if state.WorkingCopy != settings.WorkDir {
		return nil, &config.Error{Name: "DOCEDIT_WORKDIR", Err: fmt.Errorf(
			"is %s, but the sidecar's working copy is %s; both must be the same path (ATOMICD_REPOSITORY in the sidecar)",
			strconv.Quote(settings.WorkDir), strconv.Quote(state.WorkingCopy))}
	}

	// Step 6.
	token := make([]byte, tokenBytes)
	if _, err := io.ReadFull(h.Random, token); err != nil {
		return nil, fmt.Errorf("couldn't make the session token: %w", err)
	}

	// Step 7. Its errors, like those of opening the editor, are plain
	// whatever their cause, so no setting is ever blamed for them: %v drops
	// the chain.
	cert, err := selfsigned.New(h.Random, h.Now(), settings.CertHosts)
	if err != nil {
		return nil, fmt.Errorf("couldn't make the certificate: %v", err)
	}
	httpSettings := settings.HTTP
	httpSettings.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	if err := httpserver.CheckTLS(httpSettings.TLS); err != nil {
		return nil, fmt.Errorf("couldn't serve the certificate: %v", err)
	}

	// Step 8. A signal cancels ctx at once; mutations keep running until
	// shutdown reaches the OnStop functions (D13). The switch is registered
	// first so that it closes after the lifetime ends: OnStop functions run
	// in reverse.
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sw := &modeSwitch{open: (&opener{
		setup:    s,
		host:     h,
		settings: settings,
		client:   client,
		token:    token,
		lifetime: lifetime,
		out:      out,
	}).open}
	s.OnStop(sw.close)
	s.OnStop(func(context.Context) error {
		cancel()
		return nil
	})

	// Step 9.
	var mode string
	if state.Phase == setup.Ready {
		ed, err := sw.open(ctx)
		if err != nil {
			return nil, err
		}
		sw.become(ed)
		mode = "project " + ed.project + ", view " + ed.view
	} else {
		pages, err := web.NewSetup(s, web.SetupOptions{
			Client:       client,
			Ready:        sw.ready,
			RPCTimeout:   settings.RPCTimeout,
			Port:         settings.Port,
			Token:        token,
			MaxFileBytes: settings.MaxFileBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("couldn't set up the setup pages: %w", err)
		}
		sw.serve(pages)
		mode = "setup: pick a project"
	}

	// Step 10.
	svc, err := httpserver.NewService(ctx, s, h, httpSettings, sw)
	if err != nil {
		return nil, fmt.Errorf("couldn't listen on %s: %w", httpSettings.Addr, err)
	}

	// The editor now holds the port, so the link is safe to print.
	writeLines(out, "open https://"+settings.LinkAddr+"/?token="+web.TokenText(token)+"  ("+mode+")")
	writeLines(out, "the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 "+selfsigned.Fingerprint(cert)+", then proceed")
	return svc, nil
}

// sidecarRetry is the pause between two tries to reach the sidecar.
const sidecarRetry = time.Second

// stateReader is the one call the wait makes.
type stateReader interface {
	SetupState(ctx context.Context) (setup.State, error)
}

// waitForSidecar is step 4: GetSetupState until the sidecar answers, each
// try under RPCTimeout, with a pause of sidecarRetry through sleep between
// two, for at most SidecarWait. Only a sidecar that can't be reached, or
// that doesn't answer in time, is tried again: any other failure is an
// answer, and ends the wait at once.
//
// The number of tries is bounded as well as the time, so a sleep that
// returns at once, as a test's does, still ends the wait: SidecarWait
// allows one try, then one more per pause.
func waitForSidecar(ctx context.Context, sidecar stateReader, sleep func(context.Context, time.Duration) error, settings Settings) (setup.State, error) {
	ctx, cancel := context.WithTimeout(ctx, settings.SidecarWait)
	defer cancel()
	pauses := int64(settings.SidecarWait / sidecarRetry)
	var last error
	for i := int64(0); ; i++ {
		callCtx, cancelCall := context.WithTimeout(ctx, settings.RPCTimeout)
		state, err := sidecar.SetupState(callCtx)
		cancelCall()
		if err == nil {
			return state, nil
		}
		last = err
		if se, ok := errors.AsType[*setup.Error](err); !ok || (se.Reason != setup.Unavailable && se.Reason != setup.Timeout) {
			return setup.State{}, fmt.Errorf("couldn't read the sidecar's setup state: %w", err)
		}
		if i >= pauses || sleep(ctx, sidecarRetry) != nil {
			break
		}
	}
	return setup.State{}, fmt.Errorf("the sidecar isn't answering on DOCEDIT_ATOMICD_SOCKET (%s) after DOCEDIT_SIDECAR_WAIT (%s); check that atomicd is running: %w", settings.Socket, settings.SidecarWait, last)
}

// editing is what the switch opens: the editor's web handler, the working
// copy's root it reads and writes through, and the labels of the link.
type editing struct {
	handler http.Handler
	root    *os.Root
	project string // origin's URL, normalised
	view    string // the current view
}

// opener opens the editor on a Ready sidecar. Its fields are set once, by
// Init.
type opener struct {
	setup    *humus.Setup
	host     Host
	settings Settings
	client   *atomicrpc.Client
	token    []byte
	lifetime context.Context
	out      io.Writer
}

// open runs the switch's first three steps (sidecar design §12.8): Verify,
// then open the working copy and sweep the editor's temporary files, then
// build the editor and its web handler. Verify's warnings are written to
// stderr and shown by the editor. Nothing it opened stays open when it
// fails.
func (o *opener) open(ctx context.Context) (editing, error) {
	sidecar := &sidecarAdapter{client: o.client}
	outcome, err := verify(ctx, sidecar, o.settings)
	if err != nil {
		return editing{}, err
	}
	for _, w := range outcome.Warnings {
		writeLines(o.out, w)
	}

	root, err := o.host.Roots.OpenRoot(o.settings.WorkDir)
	if err != nil {
		return editing{}, fmt.Errorf("couldn't open the working copy at %s: %w", o.settings.WorkDir, err)
	}
	handler, err := o.build(sidecar, root, outcome)
	if err != nil {
		// The build's error is the one worth reporting.
		_ = root.Close()
		return editing{}, err
	}
	return editing{handler: handler, root: root, project: outcome.Project.String(), view: outcome.View}, nil
}

// build sweeps the working copy at root and builds the editor and its web
// handler on it. The repository Verify resolved is the editor's Repo.
func (o *opener) build(sidecar *sidecarAdapter, root *os.Root, outcome bootstrap.Outcome) (http.Handler, error) {
	files, err := workspace.New(root, o.settings.MaxFileBytes, maxEntries)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the working copy's files: %v", err)
	}
	if _, err := files.SweepTemps(); err != nil {
		return nil, fmt.Errorf("couldn't remove the editor's leftover temporary files: %v", err)
	}
	ed, err := editor.New(editor.Config{
		Repo:           sidecar.resolved,
		Files:          files,
		Now:            o.host.Now,
		Lifetime:       o.lifetime,
		LockWait:       lockWait,
		RPCTimeout:     o.settings.RPCTimeout,
		PushTimeout:    o.settings.PushTimeout,
		RequestTimeout: o.settings.RequestTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the editor: %w", err)
	}
	handler, err := web.New(o.setup, web.Options{
		Editor:       ed,
		Port:         o.settings.Port,
		Token:        o.token,
		MaxFileBytes: o.settings.MaxFileBytes,
		Project:      outcome.Project.String(),
		WorkDir:      o.settings.WorkDir,
		Warnings:     outcome.Warnings,
	})
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the web UI: %w", err)
	}
	return handler, nil
}

// modeSwitch is the one handler the server serves (sidecar design §12.8). It
// holds the setup pages' handler or the editor's, and switches from the
// first to the second once, when ready first succeeds.
type modeSwitch struct {
	// open opens the editor. It is set once, by Init.
	open func(ctx context.Context) (editing, error)

	// switching serialises ready and close, so the switch runs once and
	// nothing it opens outlives close.
	switching sync.Mutex

	mu      sync.Mutex
	current http.Handler
	root    *os.Root // the working copy's root, once editing
	editing bool
	closed  bool
}

// ServeHTTP serves r with the handler of the current mode.
func (m *modeSwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	h := m.current
	m.mu.Unlock()
	h.ServeHTTP(w, r)
}

// serve sets the setup pages' handler, before anything is served.
func (m *modeSwitch) serve(h http.Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.current = h
}

// become swaps in the editor ed: the switch's last step.
func (m *modeSwitch) become(ed editing) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.current = ed.handler
	m.root = ed.root
	m.editing = true
}

// ready is the setup pages' ready function: the switch. The first call to
// succeed opens the editor and swaps it in; every later call finds that done
// and returns nil at once. A failed call swaps nothing, so the next one tries
// again.
func (m *modeSwitch) ready(ctx context.Context) error {
	m.switching.Lock()
	defer m.switching.Unlock()
	m.mu.Lock()
	done, closed := m.editing, m.closed
	m.mu.Unlock()
	switch {
	case done:
		return nil
	case closed:
		return errors.New("the editor is stopping")
	}
	ed, err := m.open(ctx)
	if err != nil {
		return err
	}
	m.become(ed)
	return nil
}

// close closes whatever the switch opened. It is Init's OnStop, registered
// before anything is opened, because nothing can register one once the
// service runs.
func (m *modeSwitch) close(context.Context) error {
	m.switching.Lock()
	defer m.switching.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	root := m.root
	m.root = nil
	if root == nil {
		return nil
	}
	return root.Close()
}

// verify runs bootstrap.Verify under RPCTimeout. Its error is
// bootstrap's, so a *config.Error still exits 78, except that a sidecar that
// can't be reached is named after DOCEDIT_ATOMICD_SOCKET.
func verify(ctx context.Context, sidecar *sidecarAdapter, settings Settings) (bootstrap.Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, settings.RPCTimeout)
	defer cancel()
	outcome, err := bootstrap.Verify(ctx, sidecar, bootstrap.Want{Dir: settings.WorkDir})
	if re, ok := errors.AsType[*repo.Error](err); ok && re.Kind == repo.Unavailable {
		return bootstrap.Outcome{}, fmt.Errorf("the sidecar isn't answering on DOCEDIT_ATOMICD_SOCKET (%s); check that atomicd is running: %w", settings.Socket, err)
	}
	if err != nil {
		return bootstrap.Outcome{}, err
	}
	if sidecar.resolved == nil {
		return bootstrap.Outcome{}, errors.New("app: the sidecar verified the working copy without resolving it")
	}
	return outcome, nil
}

// sidecarAdapter is bootstrap's Sidecar on an *atomicrpc.Client. It keeps
// the repository it resolved, which becomes the editor's Repo.
type sidecarAdapter struct {
	client   *atomicrpc.Client
	resolved *atomicrpc.Repo
}

var (
	_ bootstrap.Sidecar = (*sidecarAdapter)(nil)
	_ editor.Repo       = (*atomicrpc.Repo)(nil)
)

// Version calls the client's Version.
func (a *sidecarAdapter) Version(ctx context.Context) (bootstrap.SidecarVersion, error) {
	v, err := a.client.Version(ctx)
	if err != nil {
		return bootstrap.SidecarVersion{}, err
	}
	return bootstrap.SidecarVersion{Implementation: v.Implementation, Protocol: v.Protocol}, nil
}

// Resolve calls the client's Resolve, and keeps the repository it returns.
func (a *sidecarAdapter) Resolve(ctx context.Context, dir string) (bootstrap.WorkingCopy, error) {
	r, err := a.client.Resolve(ctx, dir)
	if err != nil {
		// A nil *atomicrpc.Repo would make a non-nil WorkingCopy.
		return nil, err
	}
	a.resolved = r
	return r, nil
}

// writeLines writes text to w, each of its lines prefixed so that every
// line Init writes starts with "atomic-doc-editor: ".
func writeLines(w io.Writer, text string) {
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		b.WriteString(linePrefix)
		b.WriteString(line)
		b.WriteByte('\n')
	}
	// A failed write to stderr has nowhere left to be reported.
	_, _ = io.WriteString(w, b.String())
}
