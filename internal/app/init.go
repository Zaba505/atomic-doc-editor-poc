package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/bootstrap"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/selfsigned"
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
// (design §6). It runs every startup step in order and returns at the first
// error: the settings, the connection to the sidecar, the verification of
// the working copy through it (sidecar design §4.5), the session token and
// the certificate. Nothing listens until the working copy is verified.
//
// The connection to the sidecar is closed when the service stops, or when
// Init fails after making it.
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

	// The startup warnings, in the order they arose. Each is also written
	// to stderr as it arises.
	var warnings []string
	warn := func(w string) {
		warnings = append(warnings, w)
		writeLines(out, w)
	}

	// Step 4.
	sidecar := &sidecarAdapter{client: client}
	outcome, err := verify(ctx, sidecar, settings)
	if err != nil {
		return nil, err
	}
	for _, w := range outcome.Warnings {
		warn(w)
	}

	// Step 5.
	root, err := h.Roots.OpenRoot(settings.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("couldn't open the working copy at %s: %w", settings.WorkDir, err)
	}
	s.OnStop(func(context.Context) error { return root.Close() })

	// Step 6. Its errors, like step 8's, are plain whatever their cause,
	// so no setting is ever blamed for them: %v drops the chain.
	files, err := workspace.New(root, settings.MaxFileBytes, maxEntries)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the working copy's files: %v", err)
	}
	if _, err := files.SweepTemps(); err != nil {
		return nil, fmt.Errorf("couldn't remove the editor's leftover temporary files: %v", err)
	}

	// Step 7.
	token := make([]byte, tokenBytes)
	if _, err := io.ReadFull(h.Random, token); err != nil {
		return nil, fmt.Errorf("couldn't make the session token: %w", err)
	}

	// Step 8.
	cert, err := selfsigned.New(h.Random, h.Now(), settings.CertHosts)
	if err != nil {
		return nil, fmt.Errorf("couldn't make the certificate: %v", err)
	}
	httpSettings := settings.HTTP
	httpSettings.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	if err := httpserver.CheckTLS(httpSettings.TLS); err != nil {
		return nil, fmt.Errorf("couldn't serve the certificate: %v", err)
	}

	// Step 9. A signal cancels ctx at once; mutations keep running until
	// shutdown reaches the OnStop functions (D13).
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.OnStop(func(context.Context) error {
		cancel()
		return nil
	})

	// Step 10. The repository Verify resolved is the editor's Repo.
	cfg := editor.Config{
		Repo:           sidecar.resolved,
		Files:          files,
		Now:            h.Now,
		Lifetime:       lifetime,
		LockWait:       lockWait,
		RPCTimeout:     settings.RPCTimeout,
		PushTimeout:    settings.PushTimeout,
		RequestTimeout: settings.RequestTimeout,
	}
	ed, err := editor.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the editor: %w", err)
	}

	// Step 11.
	handler, err := web.New(s, web.Options{
		Editor:       ed,
		Port:         settings.Port,
		Token:        token,
		MaxFileBytes: settings.MaxFileBytes,
		Project:      settings.Project.String(),
		WorkDir:      settings.WorkDir,
		Warnings:     warnings,
	})
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the web UI: %w", err)
	}

	// Step 12.
	svc, err := httpserver.NewService(ctx, s, h, httpSettings, handler)
	if err != nil {
		return nil, fmt.Errorf("couldn't listen on %s: %w", httpSettings.Addr, err)
	}

	// The editor now holds the port, so the link is safe to print.
	writeLines(out, "open https://"+settings.LinkAddr+"/?token="+web.TokenText(token)+"  (project "+settings.Project.String()+", view "+outcome.View+")")
	writeLines(out, "the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 "+selfsigned.Fingerprint(cert)+", then proceed")
	return svc, nil
}

// verify runs step 4, bootstrap.Verify, under RPCTimeout. Its error is
// bootstrap's, so a *config.Error still exits 78, except that a sidecar that
// can't be reached is named after DOCEDIT_ATOMICD_SOCKET.
func verify(ctx context.Context, sidecar *sidecarAdapter, settings Settings) (bootstrap.Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, settings.RPCTimeout)
	defer cancel()
	outcome, err := bootstrap.Verify(ctx, sidecar, bootstrap.Want{
		Project: settings.Project,
		Dir:     settings.WorkDir,
	})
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
