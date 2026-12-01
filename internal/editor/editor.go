// Package editor is the domain service behind the editor's pages (design
// §2.3): it serialises every operation on the working copy, works out each
// file's state in the dirty model (§5.3), and decides what may be opened,
// edited and saved.
//
// Everything outside the process comes in through [Config]: atomic as a
// [Repo], the working copy's files as [Files], the clock as Now and the
// service's lifetime as a context. The package reads no clock and starts no
// timer of its own; every deadline is derived from a caller's context.
package editor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// Repo is what the editor needs of atomic. *repo.Repo implements it. Later
// stories widen it with the methods they use.
type Repo interface {
	Status(ctx context.Context) (repo.Status, error)
	Views(ctx context.Context) (repo.ViewList, error)
	Tracked(ctx context.Context, path string) (bool, error)
	Record(ctx context.Context, req repo.RecordRequest) (repo.Change, error)
	SwitchView(ctx context.Context, name string) error
	CreateView(ctx context.Context, name, from string) error
	Push(ctx context.Context, req repo.PushRequest) (repo.PushResult, error)
	Remotes(ctx context.Context) ([]repo.Remote, error)
}

// Files is what the editor needs of the working copy's files.
type Files interface {
	List() (workspace.Listing, error)
	Read(p workspace.Path) (workspace.Document, error)
	Write(p workspace.Path, base, text string) (workspace.Document, error)
	Stat(p workspace.Path) (fs.FileInfo, error)
}

var _ Files = (*workspace.Workspace)(nil)

// Config is everything a [Service] is built from. Every field is required
// except Cloned.
//
// It names no identity: the sidecar owns the one that signs records and
// pushes, and the editor never chooses or asks for it (sidecar design SD4,
// §4.6).
type Config struct {
	Repo     Repo
	Files    Files
	Now      func() time.Time
	Lifetime context.Context // done at shutdown; mutations derive from it (D13)
	Cloned   *repo.ViewList  // optional: the views right after a clone in this run (D20)

	LockWait, CLITimeout, PushTimeout, RequestTimeout time.Duration
}

// check names every missing required field of c in one error, or returns nil
// when every one is set. It never fills in a default.
func (c Config) check() error {
	var problems []string
	if c.Repo == nil {
		problems = append(problems, "Repo is nil")
	}
	if c.Files == nil {
		problems = append(problems, "Files is nil")
	}
	if c.Now == nil {
		problems = append(problems, "Now is nil")
	}
	if c.Lifetime == nil {
		problems = append(problems, "Lifetime is nil")
	}
	for _, d := range []struct {
		name string
		d    time.Duration
	}{
		{"LockWait", c.LockWait},
		{"CLITimeout", c.CLITimeout},
		{"PushTimeout", c.PushTimeout},
		{"RequestTimeout", c.RequestTimeout},
	} {
		if d.d <= 0 {
			problems = append(problems, fmt.Sprintf("%s must be positive, got %s", d.name, d.d))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New("editor: invalid config: " + strings.Join(problems, "; "))
}

// Service is the editor's domain service. Its methods are safe for
// concurrent use, and run one at a time (D14).
type Service struct {
	cfg Config

	// sem is the working copy's semaphore (D14, §3.4).
	sem chan struct{}

	mu     sync.Mutex
	holder string // the operation holding sem, for the Busy message

	// push is P(V) for every view, in memory (D20).
	push *pushStore

	// authors are the authors of the last change recorded in this run, or
	// nil before the first record (sidecar design §4.6). Guarded by mu.
	authors []repo.Author
}

// New returns a Service built from c. It reports every missing required field
// of c in one error, and makes no Repo or Files call. When c.Cloned names a
// current view, every view in that view's chain starts with its baseline
// from c.Cloned (D20).
func New(c Config) (*Service, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	s := &Service{cfg: c, sem: make(chan struct{}, 1), push: newPushStore()}
	if c.Cloned != nil && c.Cloned.CurrentView != nil {
		s.push.setBaselines(*c.Cloned, names(chain(*c.Cloned, *c.Cloned.CurrentView)))
	}
	return s, nil
}

// acquire takes the semaphore for op. It first tries without waiting; only
// when the semaphore is held does it wait, for at most LockWait and never
// past ctx. When the wait ends without it, the error is a Busy *Refusal
// naming the operation that holds it. Call release exactly once, after the
// operation's last Repo or Files call.
//
// The holder's name is never cleared on release, so it is never empty while
// the semaphore is held. An uncontended take records it in the same critical
// section; only a take that had to wait leaves, for the moment before it
// records its own name, the name of the holder it just replaced.
func (s *Service) acquire(ctx context.Context, op string) (release func(), err error) {
	release = func() { <-s.sem }

	s.mu.Lock()
	select {
	case s.sem <- struct{}{}:
		s.holder = op
		s.mu.Unlock()
		return release, nil
	default:
	}
	s.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, s.cfg.LockWait)
	defer cancel()
	select {
	case s.sem <- struct{}{}:
	case <-wait.Done():
		return nil, &Refusal{Reason: Busy, Message: "busy with " + s.holding() + "; try again"}
	}
	s.mu.Lock()
	s.holder = op
	s.mu.Unlock()
	return release, nil
}

// lastAuthors returns a copy of the authors of the last change recorded in
// this run, or nil before the first record.
func (s *Service) lastAuthors() []repo.Author {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.authors)
}

// remember keeps authors as the last recorded change's authors.
func (s *Service) remember(authors []repo.Author) {
	authors = slices.Clone(authors)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authors = authors
}

// holding returns the operation that holds, or last held, the semaphore.
func (s *Service) holding() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holder == "" {
		return "another operation"
	}
	return s.holder
}

// status runs Repo.Status under context.WithTimeout(base, CLITimeout).
func (s *Service) status(base context.Context) (repo.Status, error) {
	ctx, cancel := context.WithTimeout(base, s.cfg.CLITimeout)
	defer cancel()
	st, err := s.cfg.Repo.Status(ctx)
	if err != nil {
		return repo.Status{}, repoError("status", err)
	}
	return st, nil
}

// tracked runs Repo.Tracked under context.WithTimeout(base, CLITimeout).
func (s *Service) tracked(base context.Context, p workspace.Path) (bool, error) {
	ctx, cancel := context.WithTimeout(base, s.cfg.CLITimeout)
	defer cancel()
	ok, err := s.cfg.Repo.Tracked(ctx, p.String())
	if err != nil {
		return false, repoError("tracked", err)
	}
	return ok, nil
}

// lockedMessage is the Locked refusal's message (§7).
const lockedMessage = "another atomic command is using this working copy (a terminal or an agent hook?)"

// repoError turns an error from a Repo call into what a Service method
// returns: a Locked *repo.Error becomes a Locked *Refusal, and every other
// error is a failure that wraps it.
func repoError(op string, err error) error {
	var re *repo.Error
	if errors.As(err, &re) && re.Kind == repo.Locked {
		return lockedRefusal(re)
	}
	return fmt.Errorf("editor: %s: %w", op, err)
}

// lockedRefusal is the Locked *Refusal for atomic's Locked error re.
func lockedRefusal(re *repo.Error) *Refusal {
	return &Refusal{Reason: Locked, Message: lockedMessage, Atomic: re}
}

// checkView refuses a form rendered on another view than the current one
// (§5.3, the view check).
func checkView(view string, st repo.Status) error {
	if view == st.View {
		return nil
	}
	return &Refusal{
		Reason:  ViewChanged,
		Message: "the current view changed outside the editor (now " + st.View + "); reload",
	}
}
