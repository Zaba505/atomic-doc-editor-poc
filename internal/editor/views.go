package editor

import (
	"context"
	"errors"
	"slices"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// SwitchRequest is one submission of the viewbar's switch form: the view the
// form was rendered on, the view to switch to, and the file open at the time.
type SwitchRequest struct {
	From, To string
	Open     workspace.Path // optional: the open file; the zero Path means none
}

// Switched is what a successful [Service.SwitchView] did.
type Switched struct {
	From, To   string // To: status.view after the switch
	NoOp       bool   // To == From, so nothing ran
	OpenExists bool   // Open is set and Files.Stat still finds it
}

// CreateViewRequest is one submission of the new-view form: the view it was
// rendered on, the new view's name, and whether to switch to it.
type CreateViewRequest struct {
	From, Name string
	Switch     bool
}

// CreatedView is what a successful [Service.CreateView] did.
type CreatedView struct {
	Name, From  string
	Seeded      int  // the new view's change_count, from Views() after the create
	SeededKnown bool // false when that read failed or didn't list the view
	Switched    bool

	// NotSwitched is set when Switch was asked for but not done, and holds
	// what SwitchView would have returned: a *Refusal, a *SwitchFailed, or,
	// when a read before the switch failed, any other error.
	NotSwitched error
}

// SwitchFailed is a switch that atomic failed for a reason the gate didn't
// foresee (§5.4, Select a view). Current is the view the working copy is on
// after the failure, re-read from Status, or "" when that read failed.
type SwitchFailed struct {
	Current string
	Err     error
}

// Error returns "editor: view switch failed: " followed by Err's text, or
// "editor: view switch failed" when Err is nil.
func (e *SwitchFailed) Error() string {
	if e.Err == nil {
		return "editor: view switch failed"
	}
	return "editor: view switch failed: " + e.Err.Error()
}

// Unwrap returns Err.
func (e *SwitchFailed) Unwrap() error { return e.Err }

// The messages of the refusals SwitchView and CreateView give (§7).
const dirtyMessage = "the working copy has unrecorded changes"

func viewNotFoundMessage(name string) string { return "there is no view named " + name }

func viewExistsMessage(name string) string { return "a view named " + name + " already exists" }

// SwitchView switches the working copy from req.From to req.To, following
// §5.4 (Select a view). It refuses, calling nothing after the refusing gate:
// a busy semaphore; a To that Views() doesn't list, compared byte for byte;
// a form from another view; and a working copy with any status entry at all,
// listing each with its advice (D4). To == From is a no-op that reads no
// Status. It never asks atomic to force or stash (D4).
//
// Its reads run under ctx with RPCTimeout. The switch itself runs under the
// service's lifetime with RPCTimeout, so that closing the tab never stops
// atomic halfway (D13).
func (s *Service) SwitchView(ctx context.Context, req SwitchRequest) (Switched, error) {
	release, err := s.acquire(ctx, "view switch")
	if err != nil {
		return Switched{}, err
	}
	defer release()

	list, err := s.views(ctx)
	if err != nil {
		return Switched{}, err
	}
	if !listed(list, req.To) {
		return Switched{}, &Refusal{Reason: ViewNotFound, Message: viewNotFoundMessage(req.To)}
	}
	if req.To == req.From {
		return Switched{From: req.From, To: req.To, NoOp: true, OpenExists: s.openExists(req.Open)}, nil
	}

	if err := s.switchTo(ctx, req.From, req.To); err != nil {
		return Switched{}, err
	}

	to := req.To
	if st, err := s.status(ctx); err == nil {
		to = st.View
	}
	return Switched{From: req.From, To: to, OpenExists: s.openExists(req.Open)}, nil
}

// CreateView creates the draft view req.Name from the current view, following
// §5.4 (Create a view), and with req.Switch then switches to it. It refuses,
// calling nothing after the refusing gate: a name the editor wouldn't create
// (before the semaphore); a busy semaphore; a form from another view; and a
// name Views() already lists. Creating never touches the files, so no dirty
// gate applies to it (§5.3).
//
// Once the view exists it is local-only in the push state, and CreateView
// returns no error: a switch that was asked for and refused or failed is in
// NotSwitched instead. The view is always created and switched to in two
// calls, never one (D5).
//
// Its reads run under ctx with RPCTimeout. The create and the switch run
// under the service's lifetime with RPCTimeout (D13).
func (s *Service) CreateView(ctx context.Context, req CreateViewRequest) (CreatedView, error) {
	if err := repo.ValidNewViewName(req.Name); err != nil {
		return CreatedView{}, &Refusal{Reason: InvalidViewName, Message: err.Error()}
	}

	release, err := s.acquire(ctx, "view create")
	if err != nil {
		return CreatedView{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return CreatedView{}, err
	}
	if err := checkView(req.From, st); err != nil {
		return CreatedView{}, err
	}
	list, err := s.views(ctx)
	if err != nil {
		return CreatedView{}, err
	}
	if listed(list, req.Name) {
		return CreatedView{}, &Refusal{Reason: ViewExists, Message: viewExistsMessage(req.Name)}
	}

	// From is always the current view (D5); the view check made them equal.
	from := st.View
	if err := s.createView(req.Name, from); err != nil {
		return CreatedView{}, createError(err, req.Name)
	}
	s.push.markLocalOnly(req.Name)

	created := CreatedView{Name: req.Name, From: from}
	if list, err := s.views(ctx); err == nil {
		if i := slices.IndexFunc(list.Views, func(v repo.View) bool { return v.Name == req.Name }); i >= 0 {
			created.Seeded, created.SeededKnown = list.Views[i].ChangeCount, true
		}
	}

	if !req.Switch {
		return created, nil
	}
	if err := s.switchTo(ctx, from, req.Name); err != nil {
		created.NotSwitched = err
		return created, nil
	}
	created.Switched = true
	return created, nil
}

// switchTo runs the switch gate and the switch from from to to, under a
// semaphore the caller holds: a fresh Status; the view check; the any-entry
// gate (D4); and Repo.SwitchView(to), with its error mapped.
func (s *Service) switchTo(ctx context.Context, from, to string) error {
	st, err := s.status(ctx)
	if err != nil {
		return err
	}
	if err := checkView(from, st); err != nil {
		return err
	}
	if len(st.Entries) > 0 {
		// The refusal must list every entry with the advice the changes
		// panel gives it, so an entry that can't be classified is a failure
		// here, as it is in Changes.
		entries, err := s.blockers(st)
		if err != nil {
			return err
		}
		return &Refusal{Reason: Dirty, Message: dirtyMessage, Entries: entries}
	}

	err = s.switchView(to)
	if err == nil {
		return nil
	}
	var re *repo.Error
	if errors.As(err, &re) {
		switch re.Kind {
		case repo.UnrecordedChanges:
			// A race: something wrote to the working copy after the gate.
			// Atomic has already refused, so this stays a Dirty refusal;
			// the entries are best effort, and none when they can't be read
			// or classified.
			ref := &Refusal{Reason: Dirty, Message: dirtyMessage, Atomic: re}
			if st, err := s.status(ctx); err == nil {
				if entries, err := s.blockers(st); err == nil {
					ref.Entries = entries
				}
			}
			return ref
		case repo.ViewNotFound:
			return &Refusal{Reason: ViewNotFound, Message: viewNotFoundMessage(to), Atomic: re}
		case repo.Locked:
			return repoError("view switch", err)
		}
	}
	failed := &SwitchFailed{Err: err}
	if st, err := s.status(ctx); err == nil {
		failed.Current = st.View
	}
	return failed
}

// blockers returns one Blocker per entry of st, in order, each with its code
// and the advice the changes panel gives it (§5.3).
func (s *Service) blockers(st repo.Status) ([]Blocker, error) {
	out := make([]Blocker, 0, len(st.Entries))
	for _, e := range st.Entries {
		c, err := s.classify(e)
		if err != nil {
			return nil, err
		}
		out = append(out, Blocker{Path: e.Path, Code: e.Code, Advice: c.Advice})
	}
	return out, nil
}

// switchView runs Repo.SwitchView under context.WithTimeout(Lifetime,
// RPCTimeout).
func (s *Service) switchView(name string) error {
	ctx, cancel := context.WithTimeout(s.cfg.Lifetime, s.cfg.RPCTimeout)
	defer cancel()
	return s.cfg.Repo.SwitchView(ctx, name)
}

// createView runs Repo.CreateView under context.WithTimeout(Lifetime,
// RPCTimeout).
func (s *Service) createView(name, from string) error {
	ctx, cancel := context.WithTimeout(s.cfg.Lifetime, s.cfg.RPCTimeout)
	defer cancel()
	return s.cfg.Repo.CreateView(ctx, name, from)
}

// createError turns Repo.CreateView's error into what CreateView returns.
func createError(err error, name string) error {
	var re *repo.Error
	if errors.As(err, &re) && re.Kind == repo.ViewExists {
		return &Refusal{Reason: ViewExists, Message: viewExistsMessage(name), Atomic: re}
	}
	return repoError("view create", err)
}

// listed reports whether list holds a view named exactly name.
func listed(list repo.ViewList, name string) bool {
	return slices.ContainsFunc(list.Views, func(v repo.View) bool { return v.Name == name })
}

// openExists reports whether p is set and Files.Stat finds it. Any Stat
// error is false.
func (s *Service) openExists(p workspace.Path) bool {
	if p == (workspace.Path{}) {
		return false
	}
	_, err := s.cfg.Files.Stat(p)
	return err == nil
}
