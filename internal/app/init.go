package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/humus"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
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

	// noIdentity is design §7's no-identity text.
	noIdentity = "No Atomic identity: recording and pushing are disabled. Create one with `atomic identity new <name> --email <email> --set-default` and register it with `atomic identity register https://atomic.storage`."
)

// Init builds the editor on h and returns its one Service, the HTTPS server
// (design §6). It runs every startup step in order and returns at the first
// error: the settings, atomic's version, the clone or the verify of the
// working copy, the identity check, the session token and the certificate.
// Nothing listens until the working copy is ready, so a failed clone never
// holds the port.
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

	// Steps 2 and 3.
	settings, err := ReadSettings(ctx, s.Process.Environment, h.Files)
	if err != nil {
		return nil, err
	}

	// Step 4.
	env, err := atomiccli.ChildEnv(s.Process.Environment)
	if err != nil {
		return nil, fmt.Errorf("couldn't build atomic's environment: %w", err)
	}

	// Step 5.
	client, err := atomiccli.NewClient(h.Programs, settings.Atomic, env)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up atomic: %w", err)
	}

	// The startup warnings, in the order they arose. Each is also written
	// to stderr as it arises.
	var warnings []string
	warn := func(w string) {
		warnings = append(warnings, w)
		writeLines(out, w)
	}

	// Step 6.
	if w := versionWarning(ctx, client, settings); w != "" {
		warn(w)
	}

	// Step 7.
	outcome, err := ensureWorkingCopy(ctx, h, client, settings)
	if err != nil {
		return nil, err
	}
	for _, w := range outcome.Warnings {
		warn(w)
	}

	// Step 8.
	root, err := h.Roots.OpenRoot(settings.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("couldn't open the working copy at %s: %w", settings.WorkDir, err)
	}
	s.OnStop(func(context.Context) error { return root.Close() })

	// Step 9. Its errors, like step 13's, are plain whatever their cause,
	// so no setting is ever blamed for them: %v drops the chain.
	files, err := workspace.New(root, settings.MaxFileBytes, maxEntries)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the working copy's files: %v", err)
	}
	if _, err := files.SweepTemps(); err != nil {
		return nil, fmt.Errorf("couldn't remove the editor's leftover temporary files: %v", err)
	}

	// Step 10.
	r, err := repo.Open(client, settings.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("couldn't open the working copy at %s: %w", settings.WorkDir, err)
	}

	// Step 11.
	if err := verifyIdentity(ctx, r, settings, out); err != nil {
		return nil, err
	}

	// Step 12.
	token := make([]byte, tokenBytes)
	if _, err := io.ReadFull(h.Random, token); err != nil {
		return nil, fmt.Errorf("couldn't make the session token: %w", err)
	}

	// Step 13.
	cert, err := selfsigned.New(h.Random, h.Now(), settings.CertHosts)
	if err != nil {
		return nil, fmt.Errorf("couldn't make the certificate: %v", err)
	}
	httpSettings := settings.HTTP
	httpSettings.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	if err := httpserver.CheckTLS(httpSettings.TLS); err != nil {
		return nil, fmt.Errorf("couldn't serve the certificate: %v", err)
	}

	// Step 14. A signal cancels ctx at once; mutations keep running until
	// shutdown reaches the OnStop functions (D13).
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.OnStop(func(context.Context) error {
		cancel()
		return nil
	})

	// Step 15.
	cfg := editor.Config{
		Repo:           r,
		Files:          files,
		Now:            h.Now,
		Lifetime:       lifetime,
		Identity:       settings.Identity,
		LockWait:       lockWait,
		CLITimeout:     settings.CLITimeout,
		PushTimeout:    settings.PushTimeout,
		RequestTimeout: settings.RequestTimeout,
	}
	if outcome.Cloned {
		views := outcome.Views
		cfg.Cloned = &views
	}
	ed, err := editor.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("couldn't set up the editor: %w", err)
	}

	// Step 16.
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

	// Step 17.
	svc, err := httpserver.NewService(ctx, s, h, httpSettings, handler)
	if err != nil {
		return nil, fmt.Errorf("couldn't listen on %s: %w", httpSettings.Addr, err)
	}

	// The editor now holds the port, so the link is safe to print.
	writeLines(out, "open https://"+httpSettings.Addr+"/?token="+web.TokenText(token)+"  (project "+settings.Project.String()+", view "+outcome.View+")")
	writeLines(out, "the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 "+selfsigned.Fingerprint(cert)+", then proceed")
	return svc, nil
}

// versionWarning runs step 6 and returns its warning, or "" for a tested
// atomic. An untested or unreadable version never stops startup (§3.3).
func versionWarning(ctx context.Context, client *atomiccli.Client, settings Settings) string {
	ctx, cancel := context.WithTimeout(ctx, settings.CLITimeout)
	defer cancel()
	v, err := repo.ReadVersion(ctx, client, settings.Home)
	if err != nil {
		return "couldn't read atomic's version (" + oneLine(err.Error()) + "); this editor is tested with atomic 0.22.x"
	}
	if !v.Tested() {
		return fmt.Sprintf("atomic %d.%d.%d is untested; this editor is tested with atomic 0.22.x", v.Major, v.Minor, v.Patch)
	}
	return ""
}

// ensureWorkingCopy runs step 7 under CloneTimeout. Its error is
// bootstrap's, unchanged, so a *config.Error still exits 78.
func ensureWorkingCopy(ctx context.Context, h Host, client *atomiccli.Client, settings Settings) (bootstrap.Outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, settings.CloneTimeout)
	defer cancel()
	return bootstrap.EnsureWorkingCopy(ctx, h.Files, atomicAdapter{client: client}, bootstrap.Want{
		Project:        settings.Project,
		Dir:            settings.WorkDir,
		View:           settings.View,
		RequestTimeout: settings.RequestTimeout,
	})
}

// identityRepo is what the identity check needs of a working copy.
type identityRepo interface {
	Whoami(ctx context.Context) (repo.Identity, error)
	IdentityByName(ctx context.Context, name string) (repo.Identity, error)
}

// verifyIdentity is step 11. A DOCEDIT_IDENTITY that names no identity is a
// config error. No default identity is a warning on stderr only: the page's
// banner comes from the editor's Overview, so it goes once one exists.
func verifyIdentity(ctx context.Context, r identityRepo, settings Settings, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, settings.CLITimeout)
	defer cancel()
	if settings.Identity != "" {
		_, err := r.IdentityByName(ctx, settings.Identity)
		switch {
		case errors.Is(err, repo.ErrIdentityNotFound):
			return &config.Error{
				Name: "DOCEDIT_IDENTITY",
				Err:  fmt.Errorf("atomic has no identity of that name; run `atomic identity list` to see the identities there are: %w", err),
			}
		case err != nil:
			return fmt.Errorf("couldn't check DOCEDIT_IDENTITY: %w", err)
		}
		return nil
	}
	_, err := r.Whoami(ctx)
	switch {
	case errors.Is(err, repo.ErrNoIdentity):
		writeLines(out, noIdentity)
	case err != nil:
		return fmt.Errorf("couldn't read the default identity: %w", err)
	}
	return nil
}

// atomicAdapter is bootstrap's Atomic on an atomiccli.Client.
type atomicAdapter struct {
	client *atomiccli.Client
}

var _ bootstrap.Atomic = atomicAdapter{}

// Clone runs repo.Clone.
func (a atomicAdapter) Clone(ctx context.Context, req repo.CloneRequest) error {
	return repo.Clone(ctx, a.client, req)
}

// Open returns repo.Open's *repo.Repo as a bootstrap.Repo.
func (a atomicAdapter) Open(dir string) (bootstrap.Repo, error) {
	r, err := repo.Open(a.client, dir)
	if err != nil {
		// A nil *repo.Repo would make a non-nil bootstrap.Repo.
		return nil, err
	}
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

// oneLine joins a multi-line text into one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
