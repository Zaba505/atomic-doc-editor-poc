// Package bootstrap is the editor's startup flow (design §4.1): before it
// listens, the editor either clones the configured project into the working
// directory, or checks that the directory is already a clone of exactly that
// project.
//
// [Verify] is the sidecar's version of that check (sidecar design §4.5): it
// never clones, and asks the sidecar instead of the filesystem. It replaces
// [EnsureWorkingCopy] once the editor runs on the sidecar.
//
// Everything outside the process comes in as an argument: the filesystem as
// an [FS], atomic as an [Atomic], and the sidecar as a [Sidecar]. The only os
// function the package calls is [os.SameFile], which compares two FileInfos
// the [FS] returned.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/z5labs/bedrock/config"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// The settings a config error can name.
const (
	settingWorkDir = "DOCEDIT_WORKDIR"
	settingProject = "DOCEDIT_PROJECT_URL"
	settingView    = "DOCEDIT_VIEW"
)

// FS is satisfied by host.OSFilesystem and by hosttest's *Filesystem; tests
// use the latter (design §9).
type FS interface {
	Stat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
}

// Repo is an opened working copy.
type Repo interface {
	Status(ctx context.Context) (repo.Status, error)
	Views(ctx context.Context) (repo.ViewList, error)
	RemoteViews(ctx context.Context, remote string) (repo.ViewList, error)
	Remotes(ctx context.Context) ([]repo.Remote, error)
}

// Atomic clones a project and opens a working copy.
type Atomic interface {
	Clone(ctx context.Context, req repo.CloneRequest) error
	Open(dir string) (Repo, error)
}

// Want is the working copy the settings ask for. [Verify] reads only Project
// and Dir.
type Want struct {
	Project        repo.ProjectURL // DOCEDIT_PROJECT_URL
	Dir, View      string          // DOCEDIT_WORKDIR, absolute and clean; DOCEDIT_VIEW
	RequestTimeout time.Duration   // passed to the clone
}

// Outcome is what [EnsureWorkingCopy] or [Verify] found or did.
type Outcome struct {
	Cloned   bool // always false from Verify
	View     string
	Views    repo.ViewList // from EnsureWorkingCopy, when Cloned: the views right after the clone (the push baselines, D20); from Verify, always the local views
	Warnings []string
}

// EnsureWorkingCopy clones w.Project into w.Dir if w.Dir is missing or empty,
// then checks that w.Dir is an Atomic working copy of exactly w.Project
// (design §4.1).
//
// An error that a setting can fix is a *config.Error from
// github.com/z5labs/bedrock/config, naming DOCEDIT_WORKDIR,
// DOCEDIT_PROJECT_URL or DOCEDIT_VIEW. Every other error is plain, with no
// *config.Error in its chain.
//
// If the clone it started fails, including by ctx ending, or the remote lacks
// the view, it removes w.Dir (D15). It never removes a directory that existed
// and wasn't empty.
func EnsureWorkingCopy(ctx context.Context, fsys FS, a Atomic, w Want) (Outcome, error) {
	if err := checkArgs(fsys, a, w); err != nil {
		return Outcome{}, err
	}
	b := &bootstrap{fsys: fsys, atomic: a, want: w}
	return b.run(ctx)
}

func checkArgs(fsys FS, a Atomic, w Want) error {
	switch {
	case fsys == nil:
		return errors.New("bootstrap: nil FS")
	case a == nil:
		return errors.New("bootstrap: nil Atomic")
	case !filepath.IsAbs(w.Dir):
		return errors.New("bootstrap: Want.Dir isn't absolute")
	case filepath.Clean(w.Dir) != w.Dir:
		return errors.New("bootstrap: Want.Dir isn't clean")
	case w.View == "":
		return errors.New("bootstrap: Want.View is empty")
	case w.Project == (repo.ProjectURL{}):
		return errors.New("bootstrap: Want.Project is the zero ProjectURL")
	case w.RequestTimeout <= 0:
		return errors.New("bootstrap: Want.RequestTimeout isn't positive")
	}
	return nil
}

// bootstrap is one run of EnsureWorkingCopy.
type bootstrap struct {
	fsys     FS
	atomic   Atomic
	want     Want
	created  bool
	warnings []string
}

func (b *bootstrap) warn(s string) { b.warnings = append(b.warnings, s) }

func (b *bootstrap) run(ctx context.Context) (Outcome, error) {
	dir := b.want.Dir

	// Step 1.
	missing, err := b.checkDir()
	if err != nil {
		return Outcome{}, err
	}
	if missing {
		if err := b.clone(ctx); err != nil {
			return Outcome{}, err
		}
		b.created = true
	}

	// Step 2.
	fi, err := b.fsys.Stat(filepath.Join(dir, ".atomic", "atomic.redb"))
	if err != nil || !fi.Mode().IsRegular() {
		return Outcome{}, configError(settingWorkDir, dir+" exists but isn't an Atomic working copy; atomic clone needs a directory that doesn't exist", err)
	}

	// Step 3.
	r, err := b.atomic.Open(dir)
	if err != nil {
		return Outcome{}, fmt.Errorf("couldn't open the working copy at %s: %w", dir, err)
	}
	status, err := r.Status(ctx)
	if err != nil {
		return Outcome{}, b.statusError(err)
	}

	// Step 4.
	if err := b.checkRoot(status.RepositoryRoot); err != nil {
		return Outcome{}, err
	}

	// Step 5.
	if err := b.checkRemotes(ctx, r); err != nil {
		return Outcome{}, err
	}

	// Step 6.
	views, err := b.checkViews(ctx, r, status.View)
	if err != nil {
		return Outcome{}, err
	}

	// Step 7.
	out := Outcome{Cloned: b.created, View: status.View, Warnings: b.warnings}
	if b.created {
		out.Views = views
	}
	return out, nil
}

// checkDir is step 1's Stat. It reports whether Dir is missing, after
// removing it if it was an empty directory.
func (b *bootstrap) checkDir() (missing bool, err error) {
	dir := b.want.Dir
	fi, err := b.fsys.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("couldn't check %s: %w", dir, err)
	case !fi.IsDir():
		return false, configError(settingWorkDir, dir+" exists and isn't a directory", nil)
	}
	entries, err := b.fsys.ReadDir(dir)
	if err != nil {
		return false, fmt.Errorf("couldn't read %s: %w", dir, err)
	}
	if len(entries) > 0 {
		return false, nil
	}
	// atomic refuses an existing empty directory, so it is removed and
	// cloned into as though it were missing.
	if err := b.fsys.Remove(dir); err != nil {
		return false, fmt.Errorf("couldn't remove the empty directory %s: %w", dir, err)
	}
	return true, nil
}

// clone runs the .git walk, creates Dir's parent and clones into Dir.
func (b *bootstrap) clone(ctx context.Context) error {
	dir := b.want.Dir
	parent := filepath.Dir(dir)
	if err := b.gitWalk(parent); err != nil {
		return err
	}
	if err := b.fsys.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("couldn't create %s: %w", parent, err)
	}
	err := b.atomic.Clone(ctx, repo.CloneRequest{
		Project:        b.want.Project,
		View:           b.want.View,
		Parent:         parent,
		Dir:            dir,
		RequestTimeout: b.want.RequestTimeout,
	})
	if err == nil {
		return nil
	}
	return b.cloneError(err)
}

// gitWalk stats <a>/.git for every ancestor <a> from start up to and
// including the root.
func (b *bootstrap) gitWalk(start string) error {
	for a := start; ; a = filepath.Dir(a) {
		_, err := b.fsys.Stat(filepath.Join(a, ".git"))
		switch {
		case err == nil:
			return configError(settingWorkDir, b.want.Dir+" is inside a Git checkout at "+a+"; Atomic binds the working copy's location to Git admin paths", nil)
		case errors.Is(err, fs.ErrNotExist):
		default:
			b.warn("couldn't check above " + a + " for .git")
			return nil
		}
		if filepath.Dir(a) == a {
			return nil
		}
	}
}

// cloneError handles a failed clone (D15).
func (b *bootstrap) cloneError(err error) error {
	dir := b.want.Dir
	var re *repo.Error
	isRepoErr := errors.As(err, &re)
	if isRepoErr && re.Kind == repo.TargetExists {
		return configError(settingWorkDir, dir+" already exists; atomic clone needs a directory that doesn't exist", err)
	}

	causes := []error{err}
	removed := "the partial clone was removed"
	rmErr := b.fsys.RemoveAll(dir)
	if rmErr != nil {
		causes = append(causes, rmErr)
		removed = "the partial clone at " + dir + " couldn't be removed; delete it before restarting"
	}

	var msg string
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), isRepoErr && re.Kind == repo.Timeout:
		if rmErr == nil {
			removed = "the partial clone at " + dir + " was removed"
		}
		msg = "clone cancelled; " + removed
	case isRepoErr && re.Kind == repo.Auth:
		msg = "atomic.storage refused your identity. Run `atomic identity whoami`, then `atomic identity register https://atomic.storage`. " + sentence(removed)
	case isRepoErr && re.Kind == repo.RemoteNotFound:
		msg = "project not found, or not visible to your identity (atomic.storage answers 404 for private projects). Check DOCEDIT_PROJECT_URL; register your identity. " + sentence(removed)
	case isRepoErr && re.Kind == repo.Offline:
		msg = "couldn't reach " + b.want.Project.String() + "; check the network or proxy settings. " + sentence(removed)
	case isRepoErr:
		msg = "clone failed (" + re.Kind.String() + "); " + removed
	default:
		msg = "clone failed (" + err.Error() + "); " + removed
	}
	return &failure{msg: msg, causes: causes}
}

// sentence capitalises s and ends it with a full stop.
func sentence(s string) string {
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// statusError maps step 3's Status failure.
func (b *bootstrap) statusError(err error) error {
	var re *repo.Error
	if errors.As(err, &re) {
		switch re.Kind {
		case repo.MovedWorkingCopy:
			return &failure{msg: "this working copy was moved or copied; Atomic binds a working copy to its path; clone again into a new directory", causes: []error{err}}
		case repo.NotRepository:
			return configError(settingWorkDir, b.want.Dir+" isn't an Atomic repository", err)
		case repo.Locked:
			return &failure{msg: "another atomic process is using " + b.want.Dir, causes: []error{err}}
		}
	}
	return fmt.Errorf("couldn't read the status of %s: %w", b.want.Dir, err)
}

// checkRoot is step 4: the repository's root must be Dir itself, compared
// by file identity rather than by path, since atomic canonicalises it.
func (b *bootstrap) checkRoot(root string) error {
	dir := b.want.Dir
	rootInfo, err := b.fsys.Stat(root)
	if err != nil {
		return fmt.Errorf("couldn't check the repository root %s: %w", root, err)
	}
	dirInfo, err := b.fsys.Stat(dir)
	if err != nil {
		return fmt.Errorf("couldn't check %s: %w", dir, err)
	}
	if !os.SameFile(rootInfo, dirInfo) {
		return configError(settingWorkDir, dir+" is inside another Atomic repository rooted at "+root, nil)
	}
	return nil
}

// checkRemotes is step 5: origin must be the configured project.
func (b *bootstrap) checkRemotes(ctx context.Context, r Repo) error {
	dir := b.want.Dir
	remotes, err := r.Remotes(ctx)
	if err != nil {
		return fmt.Errorf("couldn't list the remotes of %s: %w", dir, err)
	}
	if len(remotes) == 0 {
		return configError(settingWorkDir, dir+" looks like an incomplete clone (no remote configured); delete it and restart", nil)
	}
	for _, rm := range remotes {
		if rm.Name != "origin" {
			continue
		}
		if !rm.URL.Equal(b.want.Project) {
			return configError(settingProject, dir+" is a clone of "+rm.URL.String()+", not "+b.want.Project.String(), nil)
		}
		return nil
	}
	return configError(settingWorkDir, dir+" has no remote named origin; the editor pushes to origin", nil)
}

// checkViews is step 6. It returns the local views.
func (b *bootstrap) checkViews(ctx context.Context, r Repo, view string) (repo.ViewList, error) {
	views, err := r.Views(ctx)
	if err != nil {
		return repo.ViewList{}, fmt.Errorf("couldn't list the views of %s: %w", b.want.Dir, err)
	}
	if changeCount(views, view) != 0 {
		return views, nil
	}
	if !b.created {
		b.warn("current view " + view + " has no changes")
		return views, nil
	}

	remote, err := r.RemoteViews(ctx, "origin")
	if err != nil {
		b.warn("couldn't confirm that view '" + view + "' exists on the remote; it is empty here")
		return views, nil
	}
	if hasView(remote, view) {
		b.warn("view '" + view + "' is empty on the remote too")
		return views, nil
	}

	names := make([]string, 0, len(remote.Views))
	for _, v := range remote.Views {
		names = append(names, v.Name)
	}
	available := strings.Join(names, ", ")
	if available == "" {
		available = "none"
	}
	msg := "the remote has no view '" + view + "'; available: " + available + "; set DOCEDIT_VIEW"
	if rmErr := b.fsys.RemoveAll(b.want.Dir); rmErr != nil {
		return repo.ViewList{}, configError(settingView, msg+"; the clone at "+b.want.Dir+" couldn't be removed; delete it before restarting", rmErr)
	}
	return repo.ViewList{}, configError(settingView, msg, nil)
}

// changeCount is the change_count of the named view, or 0 if it isn't
// listed.
func changeCount(l repo.ViewList, name string) int {
	for _, v := range l.Views {
		if v.Name == name {
			return v.ChangeCount
		}
	}
	return 0
}

func hasView(l repo.ViewList, name string) bool {
	for _, v := range l.Views {
		if v.Name == name {
			return true
		}
	}
	return false
}

// configError is a *config.Error naming setting, whose message is msg and
// whose cause, if any, stays reachable through errors.Is and errors.As.
func configError(setting, msg string, cause error) error {
	var causes []error
	if cause != nil {
		causes = []error{cause}
	}
	return &config.Error{Name: setting, Err: &failure{msg: msg, causes: causes}}
}

// failure is an error whose text is a message for the user, and whose
// causes stay reachable through errors.Is and errors.As without being
// repeated in that text.
type failure struct {
	msg    string
	causes []error
}

func (f *failure) Error() string   { return f.msg }
func (f *failure) Unwrap() []error { return f.causes }
