package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/z5labs/bedrock/config"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// testedContract is the contract version this editor is tested with.
const testedContract = 2

// Sidecar is what [Verify] needs of the Atomic sidecar (sidecar design
// §4.5). A thin adapter over *atomicrpc.Client satisfies it.
type Sidecar interface {
	// Version calls GetCapabilities.
	Version(ctx context.Context) (SidecarVersion, error)
	// Resolve calls ResolveRepository on dir. A dir that isn't in an Atomic
	// working copy is a *repo.Error of kind [repo.NotRepository].
	Resolve(ctx context.Context, dir string) (WorkingCopy, error)
}

// SidecarVersion is GetCapabilities' answer.
type SidecarVersion struct {
	Implementation string // implementation_version, such as "0.22.1"
	Protocol       uint32 // protocol_version, the contract version
}

// WorkingCopy is a repository the sidecar resolved. *atomicrpc.Repo
// satisfies it.
type WorkingCopy interface {
	// Root is the workspace's root_path, as the sidecar resolved it.
	Root() string
	// Remotes calls ListRemotes.
	Remotes(ctx context.Context) ([]repo.Remote, error)
	// Views calls ListViews.
	Views(ctx context.Context) (repo.ViewList, error)
}

// Verify checks, through the sidecar, that the working copy at w.Dir is an
// Atomic working copy of exactly w.Project (sidecar design §4.5). It reads
// only w.Dir (DOCEDIT_WORKDIR) and w.Project (DOCEDIT_PROJECT_URL), and it
// never clones: the clone job does that before the editor starts (SD11).
//
// It runs four steps in order, and a step that fails stops it:
//
//  1. GetCapabilities. An untested atomic or contract version, or a failed
//     call, adds a warning and verification continues.
//  2. ResolveRepository on w.Dir, whose root_path must be exactly w.Dir.
//  3. ListRemotes, whose origin must be w.Project.
//  4. ListViews, for Outcome.View and Outcome.Views.
//
// An error that a setting can fix is a *config.Error from
// github.com/z5labs/bedrock/config, naming DOCEDIT_WORKDIR or
// DOCEDIT_PROJECT_URL. Every other error is plain, with no *config.Error in
// its chain.
//
// Outcome.Cloned is always false, so the push state starts as unknown on
// every start (design D20). Verify sets no deadline of its own; ctx carries
// the caller's.
func Verify(ctx context.Context, s Sidecar, w Want) (Outcome, error) {
	switch {
	case s == nil:
		return Outcome{}, errors.New("bootstrap: nil Sidecar")
	case !filepath.IsAbs(w.Dir):
		return Outcome{}, errors.New("bootstrap: Want.Dir isn't absolute")
	case w.Project == (repo.ProjectURL{}):
		return Outcome{}, errors.New("bootstrap: Want.Project is the zero ProjectURL")
	}

	// Step 1.
	var warnings []string
	v, err := s.Version(ctx)
	if err != nil {
		warnings = append(warnings, "couldn't read atomic's version ("+oneLine(err.Error())+"); this editor is tested with atomic 0.22.x")
	} else {
		if !testedImplementation(v.Implementation) {
			warnings = append(warnings, "atomic "+shownVersion(v.Implementation)+" is untested; this editor is tested with atomic 0.22.x")
		}
		if v.Protocol != testedContract {
			warnings = append(warnings, fmt.Sprintf("the sidecar speaks contract version %d; this editor is tested with contract version %d", v.Protocol, testedContract))
		}
	}

	// Step 2.
	wc, err := resolve(ctx, s, w.Dir)
	if err != nil {
		return Outcome{}, err
	}

	// Step 3.
	if err := checkOrigin(ctx, wc, w); err != nil {
		return Outcome{}, err
	}

	// Step 4.
	views, err := wc.Views(ctx)
	if err != nil {
		return Outcome{}, plainError("couldn't list the views of "+w.Dir, err)
	}
	if views.CurrentView == nil {
		return Outcome{}, plainError("the sidecar listed no current view for "+w.Dir, nil)
	}
	return Outcome{
		Cloned:   false,
		View:     *views.CurrentView,
		Views:    views,
		Warnings: warnings,
	}, nil
}

// resolve is step 2.
func resolve(ctx context.Context, s Sidecar, dir string) (WorkingCopy, error) {
	wc, err := s.Resolve(ctx, dir)
	if err != nil {
		var re *repo.Error
		if errors.As(err, &re) && re.Kind == repo.NotRepository {
			return nil, configError(settingWorkDir, "the sidecar found no Atomic working copy at "+dir, err)
		}
		return nil, plainError("couldn't resolve "+dir+" through the sidecar", err)
	}
	if wc == nil {
		return nil, plainError("the sidecar resolved no working copy at "+dir, nil)
	}
	if root := wc.Root(); root != dir {
		return nil, configError(settingWorkDir, "the sidecar resolved "+dir+" to the Atomic working copy rooted at "+strconv.Quote(root)+"; DOCEDIT_WORKDIR must be the working copy's root", nil)
	}
	return wc, nil
}

// checkOrigin is step 3: origin must be the configured project. The raw
// remote URL never reaches a message: a remote's URL is the parsed
// [repo.ProjectURL], zero when the URL wasn't a project URL.
func checkOrigin(ctx context.Context, wc WorkingCopy, w Want) error {
	remotes, err := wc.Remotes(ctx)
	if err != nil {
		return plainError("couldn't list the remotes of "+w.Dir, err)
	}
	for _, rm := range remotes {
		if rm.Name != "origin" {
			continue
		}
		switch {
		case rm.URL == (repo.ProjectURL{}):
			return configError(settingProject, "the remote origin of "+w.Dir+" isn't an Atomic project URL; want "+w.Project.String(), nil)
		case !rm.URL.Equal(w.Project):
			return configError(settingProject, "the remote origin of "+w.Dir+" is "+rm.URL.String()+", not "+w.Project.String(), nil)
		}
		return nil
	}
	return configError(settingProject, w.Dir+" has no remote named origin; the editor pushes to origin, which must be "+w.Project.String(), nil)
}

// testedImplementation reports whether v, an implementation_version, is in
// the 0.22.x series this editor is tested with.
func testedImplementation(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 || parts[0] != "0" || parts[1] != "22" || parts[2] == "" {
		return false
	}
	for _, r := range parts[2] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// shownVersion is v as a warning shows it: on one line, and named when the
// sidecar sent none.
func shownVersion(v string) string {
	v = oneLine(v)
	if v == "" {
		return "(no version reported)"
	}
	return v
}

// oneLine collapses every run of white space in s to a single space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// plainError is a failure no setting can fix. cause stays reachable through
// errors.Is and errors.As unless its chain holds a *config.Error, which
// would make the caller exit 78 for it; such a cause is kept as text only.
func plainError(msg string, cause error) error {
	if cause == nil {
		return &failure{msg: msg}
	}
	if _, ok := errors.AsType[*config.Error](cause); ok {
		return &failure{msg: msg + ": " + cause.Error()}
	}
	return &failure{msg: msg + ": " + cause.Error(), causes: []error{cause}}
}
