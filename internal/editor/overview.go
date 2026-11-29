package editor

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// PushState is P(V), a view's recorded changes against the remote, as this
// run knows them (§5.3, D20). The PushState prefix keeps the constants clear
// of the Pushed result type a later story adds. The zero value is none of
// them.
type PushState int

// The values of P(V).
const (
	PushStateUnknown   PushState = iota + 1 // neither cloned nor pushed in this run
	PushStatePushed                         // the view's state equals its baseline
	PushStateUnpushed                       // the view's state differs from its baseline
	PushStateLocalOnly                      // created by the editor in this run and not pushed yet
)

// String returns "unknown", "pushed", "unpushed" or "local-only", or
// "PushState(<n>)" for a value that is none of them.
func (p PushState) String() string {
	switch p {
	case PushStateUnknown:
		return "unknown"
	case PushStatePushed:
		return "pushed"
	case PushStateUnpushed:
		return "unpushed"
	case PushStateLocalOnly:
		return "local-only"
	}
	return "PushState(" + strconv.Itoa(int(p)) + ")"
}

// baseline is a view as it was right after this run's clone or last push.
type baseline struct {
	state       string // the view's State, nil as ""
	changeCount int
}

// pushStore is the in-memory push state of D20. It is lost on restart and
// sees no push made outside the editor. Its methods are safe for concurrent
// use.
type pushStore struct {
	mu        sync.Mutex
	baseline  map[string]baseline
	localOnly map[string]struct{}
}

func newPushStore() *pushStore {
	return &pushStore{baseline: map[string]baseline{}, localOnly: map[string]struct{}{}}
}

// markLocalOnly records that view was created by the editor in this run and
// hasn't been pushed.
func (p *pushStore) markLocalOnly(view string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.localOnly[view] = struct{}{}
}

// setBaselines records, for each name in views that list holds, the view's
// State (nil as "") and ChangeCount as its baseline, and removes the name
// from the local-only set. A name list doesn't hold is left as it was.
func (p *pushStore) setBaselines(list repo.ViewList, views []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, name := range views {
		i := slices.IndexFunc(list.Views, func(v repo.View) bool { return v.Name == name })
		if i < 0 {
			continue
		}
		v := list.Views[i]
		p.baseline[name] = baseline{state: deref(v.State), changeCount: v.ChangeCount}
		delete(p.localOnly, name)
	}
}

// state returns v's P(V) and, when it is PushStateUnpushed, N: how many
// changes v has gained since its baseline, never negative. N is 0 for every
// other state.
func (p *pushStore) state(v repo.View) (PushState, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.localOnly[v.Name]; ok {
		return PushStateLocalOnly, 0
	}
	b, ok := p.baseline[v.Name]
	if !ok {
		return PushStateUnknown, 0
	}
	if deref(v.State) == b.state {
		return PushStatePushed, 0
	}
	return PushStateUnpushed, max(v.ChangeCount-b.changeCount, 0)
}

// deref returns *s, or "" when s is nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// chain returns leaf and its ancestors in list, root first, following Parent.
// It stops at a nil parent, a parent list doesn't hold, or a name it has
// already visited, so a cycle ends. It returns nil when list doesn't hold
// leaf.
func chain(list repo.ViewList, leaf string) []repo.View {
	byName := make(map[string]repo.View, len(list.Views))
	for _, v := range list.Views {
		byName[v.Name] = v
	}
	var out []repo.View
	visited := map[string]bool{}
	name := leaf
	for {
		v, ok := byName[name]
		if !ok || visited[name] {
			break
		}
		visited[name] = true
		out = append(out, v)
		if v.Parent == nil {
			break
		}
		name = *v.Parent
	}
	slices.Reverse(out)
	return out
}

// names returns the name of each view in views, in order.
func names(views []repo.View) []string {
	out := make([]string, 0, len(views))
	for _, v := range views {
		out = append(out, v.Name)
	}
	return out
}

// views runs Repo.Views under context.WithTimeout(base, CLITimeout).
func (s *Service) views(base context.Context) (repo.ViewList, error) {
	ctx, cancel := context.WithTimeout(base, s.cfg.CLITimeout)
	defer cancel()
	list, err := s.cfg.Repo.Views(ctx)
	if err != nil {
		return repo.ViewList{}, repoError("views", err)
	}
	return list, nil
}

// effectiveIdentity resolves D6's one identity under
// context.WithTimeout(base, CLITimeout): Config.Identity by name when it is
// set, and atomic's default identity otherwise, never both. No identity, an
// error matching repo.ErrIdentityNotFound or repo.ErrNoIdentity, is nil with
// no error (D7). A Locked error is a Locked *Refusal, and any other error is
// a failure.
func (s *Service) effectiveIdentity(base context.Context) (*repo.Identity, error) {
	ctx, cancel := context.WithTimeout(base, s.cfg.CLITimeout)
	defer cancel()
	var (
		id  repo.Identity
		err error
	)
	if s.cfg.Identity != "" {
		id, err = s.cfg.Repo.IdentityByName(ctx, s.cfg.Identity)
	} else {
		id, err = s.cfg.Repo.Whoami(ctx)
	}
	switch {
	case errors.Is(err, repo.ErrIdentityNotFound), errors.Is(err, repo.ErrNoIdentity):
		return nil, nil
	case err != nil:
		return nil, repoError("identity", err)
	}
	return &id, nil
}

// Overview is the top of the page: the current view and where it sits, the
// views to choose from with their push state, and who signs and pushes.
type Overview struct {
	Current      string         // status.View
	Views        []ViewInfo     // the visible views, in Views() order
	Chain        []ViewInfo     // chain(list, Current), root first; empty when Current isn't listed
	Identity     *repo.Identity // nil when no effective identity resolves
	NeedsReindex bool           // status.NeedsReindex
	AllViews     bool           // the argument
}

// ViewInfo is one view in an [Overview].
type ViewInfo struct {
	Name, Scope, Parent string // Parent is "" for a root view
	Current             bool   // Name == Current
	ChangeCount         int
	Push                PushState
	Unpushed            int // N when Push == PushStateUnpushed, otherwise 0
}

// scaffoldParkView is the view atomic's clone parks its scaffold on.
const scaffoldParkView = "atomic-clone-scaffold-park"

// hiddenView reports whether name is left out of an Overview's Views unless
// all views are asked for: a stash, or the clone's scaffold park.
func hiddenView(name string) bool {
	return strings.HasPrefix(name, "stash/") || name == scaffoldParkView
}

// viewInfo returns v as an Overview shows it, current being the current view.
func (s *Service) viewInfo(v repo.View, current string) ViewInfo {
	push, n := s.push.state(v)
	return ViewInfo{
		Name:        v.Name,
		Scope:       v.Scope,
		Parent:      deref(v.Parent),
		Current:     v.Name == current,
		ChangeCount: v.ChangeCount,
		Push:        push,
		Unpushed:    n,
	}
}

// Overview returns the current view, its chain of parents, the views and
// their push state, and the effective identity. Unless allViews is set, it
// leaves out stashes and the clone's scaffold park, but never the current
// view. It only reads.
func (s *Service) Overview(ctx context.Context, allViews bool) (Overview, error) {
	release, err := s.acquire(ctx, "overview")
	if err != nil {
		return Overview{}, err
	}
	defer release()

	st, err := s.status(ctx)
	if err != nil {
		return Overview{}, err
	}
	list, err := s.views(ctx)
	if err != nil {
		return Overview{}, err
	}
	id, err := s.effectiveIdentity(ctx)
	if err != nil {
		return Overview{}, err
	}

	o := Overview{
		Current:      st.View,
		Identity:     id,
		NeedsReindex: st.NeedsReindex,
		AllViews:     allViews,
	}
	for _, v := range list.Views {
		if !allViews && v.Name != st.View && hiddenView(v.Name) {
			continue
		}
		o.Views = append(o.Views, s.viewInfo(v, st.View))
	}
	for _, v := range chain(list, st.View) {
		o.Chain = append(o.Chain, s.viewInfo(v, st.View))
	}
	return o, nil
}
