package editor

import (
	"context"
	"errors"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// originRemote is the only remote the editor pushes to (D21).
const originRemote = "origin"

// PushRequest is one submission of the push confirmation: the view it was
// rendered on, which is the view to push.
type PushRequest struct{ View string }

// PushPlan is what the push confirmation shows before anything leaves the
// machine (§5.4, Push).
type PushPlan struct {
	View       string         // status.View
	Chain      []ViewInfo     // View's chain, root first, each with Scope, Push and Unpushed
	Unrecorded int            // len(status.Entries): what the changes panel lists
	Identity   *repo.Identity // nil when no effective identity resolves
	Origin     *repo.Remote   // nil when no remote is named origin
	CanPush    bool           // Identity != nil && Origin != nil
}

// Pushed is what a successful [Service.Push] did.
type Pushed struct {
	View     string
	Identity repo.Identity // the effective identity that authenticated
	Result   repo.PushResult
}

// The messages of the refusals Push gives. Only the Auth message is shown;
// #25 renders the others' guidance itself (§7).
const (
	divergedMessage       = "the remote has this view with a different scope or parent"
	remoteRejectedMessage = "the remote refused the update"
	remoteNotFoundMessage = "origin's project wasn't found"
	offlineMessage        = "couldn't reach origin; retry later"
	pushFailedMessage     = "atomic couldn't complete the push"
)

func authMessage(name string) string { return "atomic.storage refused identity " + name }

// PushPlan returns what a push of the current view would send: the view's
// chain, root first, with each view's scope and push state; how many entries
// the changes panel lists, which aren't pushed; the effective identity; and
// origin. It only reads: it never pushes and changes no baseline.
//
// Every read runs under ctx with CLITimeout.
func (s *Service) PushPlan(ctx context.Context) (PushPlan, error) {
	release, err := s.acquire(ctx, "push plan")
	if err != nil {
		return PushPlan{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return PushPlan{}, redact("push plan", "status", err)
	}
	list, err := s.views(ctx)
	if err != nil {
		return PushPlan{}, redact("push plan", "views", err)
	}
	id, err := s.effectiveIdentity(ctx)
	if err != nil {
		return PushPlan{}, redact("push plan", "identity", err)
	}
	origin, err := s.origin(ctx)
	if err != nil {
		return PushPlan{}, redact("push plan", "remotes", err)
	}

	plan := PushPlan{
		View:       st.View,
		Unrecorded: len(st.Entries),
		Identity:   id,
		Origin:     origin,
		CanPush:    id != nil && origin != nil,
	}
	for _, v := range chain(list, st.View) {
		plan.Chain = append(plan.Chain, s.viewInfo(v, st.View))
	}
	return plan, nil
}

// origin runs Repo.Remotes under context.WithTimeout(base, CLITimeout) and
// returns the remote named exactly origin, or nil when there is none.
func (s *Service) origin(base context.Context) (*repo.Remote, error) {
	ctx, cancel := context.WithTimeout(base, s.cfg.CLITimeout)
	defer cancel()
	remotes, err := s.cfg.Repo.Remotes(ctx)
	if err != nil {
		return nil, repoError("remotes", err)
	}
	for _, r := range remotes {
		if r.Name == originRemote {
			return &r, nil
		}
	}
	return nil, nil
}

// Push pushes req.View to origin as the effective identity, following §5.4
// (Push). It holds the semaphore from before its first read until after the
// push state is updated, so every other operation meanwhile is Busy. It
// refuses, pushing nothing: a busy semaphore; a form from another view; and
// no effective identity (D7). Unrecorded entries never block it (§5.3).
//
// Its reads run under ctx with CLITimeout. The push runs under the service's
// lifetime with PushTimeout, so that closing the tab never stops it (D13).
// Success is a nil error from Repo.Push; atomic's output is not inspected.
// After a success every view in req.View's chain is Pushed; when the views
// can't be re-read, the push state stays as it was and Push still succeeds.
//
// A refusal of atomic's carries its error in Atomic and the status entries,
// which a push leaves behind, in Entries. No refusal or failure changes the
// push state, and no failure's Error names the identity or origin's URL.
func (s *Service) Push(ctx context.Context, req PushRequest) (Pushed, error) {
	release, err := s.acquire(ctx, "push")
	if err != nil {
		return Pushed{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return Pushed{}, redact("push", "status", err)
	}
	if err := checkView(req.View, st); err != nil {
		return Pushed{}, err
	}

	id, err := s.effectiveIdentity(ctx)
	if err != nil {
		return Pushed{}, redact("push", "identity", err)
	}
	if id == nil {
		return Pushed{}, &Refusal{Reason: NoIdentity, Message: noIdentityMessage}
	}

	res, err := s.runPush(repo.PushRequest{
		Remote:         originRemote,
		View:           req.View,
		Identity:       id.Name,
		RequestTimeout: s.cfg.RequestTimeout,
	})
	if err != nil {
		return Pushed{}, s.pushError(err, st, id.Name)
	}

	// The baselines are updated under the lifetime, so a closed tab can't
	// lose them.
	if list, err := s.views(s.cfg.Lifetime); err == nil {
		s.push.setBaselines(list, names(chain(list, req.View)))
	}
	return Pushed{View: req.View, Identity: *id, Result: res}, nil
}

// runPush runs Repo.Push under context.WithTimeout(Lifetime, PushTimeout).
func (s *Service) runPush(req repo.PushRequest) (repo.PushResult, error) {
	ctx, cancel := context.WithTimeout(s.cfg.Lifetime, s.cfg.PushTimeout)
	defer cancel()
	return s.cfg.Repo.Push(ctx, req)
}

// pushError turns Repo.Push's error into what Push returns. st is the Status
// Push read, for the refusal's Entries, and name the effective identity's
// name, for the Auth message.
func (s *Service) pushError(err error, st repo.Status, name string) error {
	// Output atomic printed that the editor can't read is a failure, whatever
	// Kind carries it.
	var re *repo.Error
	if !errors.As(err, &re) || errors.Is(err, repo.ErrSchema) {
		return redact("push", "atomic", err)
	}
	refusal := func(reason Reason, message string) *Refusal {
		return &Refusal{Reason: reason, Message: message, Atomic: re}
	}
	var ref *Refusal
	switch re.Kind {
	case repo.Diverged:
		ref = refusal(Diverged, divergedMessage)
	case repo.RemoteRejected:
		ref = refusal(RemoteRejected, remoteRejectedMessage)
	case repo.Auth, repo.IdentityMissing:
		ref = refusal(Auth, authMessage(name))
	case repo.RemoteNotFound:
		ref = refusal(RemoteNotFound, remoteNotFoundMessage)
	case repo.Offline, repo.Timeout:
		ref = refusal(Offline, offlineMessage)
	case repo.PushUnverified, repo.Conflict:
		ref = refusal(PushFailed, pushFailedMessage)
	case repo.Locked:
		ref = lockedRefusal(re)
	default:
		return redact("push", "atomic", err)
	}
	ref.Entries = s.pushBlockers(st)
	return ref
}

// pushBlockers returns one Blocker per entry of st, in order, each with its
// code and the advice the changes panel gives it (§5.3). The push has
// already been refused, so an entry that can't be classified keeps its path
// and code with no advice rather than turning the refusal into a failure.
func (s *Service) pushBlockers(st repo.Status) []Blocker {
	out := make([]Blocker, 0, len(st.Entries))
	for _, e := range st.Entries {
		b := Blocker{Path: e.Path, Code: e.Code}
		if c, err := s.classify(e); err == nil {
			b.Advice = c.Advice
		}
		out = append(out, b)
	}
	return out
}
