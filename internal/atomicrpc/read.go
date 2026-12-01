package atomicrpc

import (
	"cmp"
	"context"
	"encoding/base32"
	"slices"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// stateEncoding is how a merkle state is shown: RFC 4648 base32, standard
// alphabet, without padding (sidecar design §4.3).
var stateEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// The Status details that turn a MODIFIED entry into the CLI's type_changed
// and permissions_changed (§4.3, libatomic daemon/convert.rs).
const (
	detailTypeChanged        = "file type changed"
	detailPermissionsChanged = "file permissions changed"
)

// Status calls Status and returns the working copy's status (§4.3), with its
// entries sorted by path. Paths are returned exactly as the sidecar sent
// them. An entry whose FileStatus has no mapping is [repo.Internal].
func (r *Repo) Status(ctx context.Context) (repo.Status, error) {
	res, err := r.client.query.Status(ctx, &atomicpb.StatusRequest{Repository: r.repository()})
	if err != nil {
		return repo.Status{}, decode(opStatus, err)
	}
	entries := make([]repo.StatusEntry, 0, len(res.GetFiles()))
	for _, f := range res.GetFiles() {
		e, ok := statusEntry(f)
		if !ok {
			return repo.Status{}, internalError(opStatus, "the sidecar sent a file status the editor does not know: "+f.GetStatus().String())
		}
		entries = append(entries, e)
	}
	slices.SortStableFunc(entries, func(a, b repo.StatusEntry) int { return cmp.Compare(a.Path, b.Path) })

	s := repo.Status{
		SchemaVersion:   1,
		RepositoryRoot:  r.root,
		View:            res.GetView(),
		Clean:           len(entries) == 0,
		NeedsReindex:    res.GetNeedsReindex(),
		StaleIndexCount: int(res.GetStaleIndexCount()),
		Entries:         entries,
	}
	if res.GetViewMerkle() != nil {
		s.State = stateEncoding.EncodeToString(res.GetViewMerkle().GetValue())
	}
	return s, nil
}

// statusEntry maps one Status entry to the CLI's status and code (§4.3). It
// reports false for a FileStatus with no mapping.
func statusEntry(f *atomicpb.FileStatusEntry) (repo.StatusEntry, bool) {
	e := repo.StatusEntry{Path: f.GetPath()}
	if f.Details != nil {
		d := f.GetDetails()
		e.Details = &d
	}
	switch f.GetStatus() {
	case atomicpb.FileStatus_FILE_STATUS_MODIFIED:
		switch f.GetDetails() {
		case detailTypeChanged:
			e.Status, e.Code = "type_changed", "T"
		case detailPermissionsChanged:
			e.Status, e.Code = "permissions_changed", "P"
		default:
			e.Status, e.Code = "modified", "M"
		}
	case atomicpb.FileStatus_FILE_STATUS_DELETED:
		e.Status, e.Code = "deleted", "D"
	case atomicpb.FileStatus_FILE_STATUS_UNTRACKED:
		e.Status, e.Code = "untracked", "?"
	case atomicpb.FileStatus_FILE_STATUS_ADDED:
		e.Status, e.Code = "added", "A"
	case atomicpb.FileStatus_FILE_STATUS_CONFLICTED:
		e.Status, e.Code = "conflicted", "C"
	case atomicpb.FileStatus_FILE_STATUS_PENDING_UNTRACK:
		e.Status, e.Code = "pending_untrack", "U"
	default:
		return repo.StatusEntry{}, false
	}
	return e, true
}

// Tracked reports whether p, relative to the working-copy root with forward
// slashes, is tracked (§4.3). It calls Status filtered to p, with untracked
// and ignored files included: an entry for exactly p that is UNTRACKED means
// not tracked, and any other entry for p, or none, means tracked.
//
// p is sent exactly as given. The sidecar's verdict on it is the answer.
func (r *Repo) Tracked(ctx context.Context, p string) (bool, error) {
	include := true
	res, err := r.client.query.Status(ctx, &atomicpb.StatusRequest{
		Repository: r.repository(),
		Options: &atomicpb.StatusOptions{
			PathFilters:      []string{p},
			IncludeUntracked: &include,
			IncludeIgnored:   &include,
		},
	})
	if err != nil {
		return false, decode(opTracked, err)
	}
	for _, f := range res.GetFiles() {
		if f.GetPath() == p && f.GetStatus() == atomicpb.FileStatus_FILE_STATUS_UNTRACKED {
			return false, nil
		}
	}
	return true, nil
}

// Views calls ListViews and returns the working copy's views (§4.3), sorted
// by name, with Source "local". A view whose scope is neither draft nor
// shared is [repo.Internal].
func (r *Repo) Views(ctx context.Context) (repo.ViewList, error) {
	res, err := r.client.views.ListViews(ctx, &atomicpb.ListViewsRequest{Repository: r.repository()})
	if err != nil {
		return repo.ViewList{}, decode(opViews, err)
	}
	root := r.root
	l := repo.ViewList{
		SchemaVersion:  1,
		Source:         "local",
		RepositoryRoot: &root,
		Views:          make([]repo.View, 0, len(res.GetViews())),
	}
	for _, v := range res.GetViews() {
		view, ok := viewOf(v)
		if !ok {
			return repo.ViewList{}, internalError(opViews, "the sidecar sent a view scope the editor does not know: "+v.GetScope().String())
		}
		if view.Current {
			name := view.Name
			l.CurrentView = &name
		}
		l.Views = append(l.Views, view)
	}
	slices.SortStableFunc(l.Views, func(a, b repo.View) int { return cmp.Compare(a.Name, b.Name) })
	return l, nil
}

// viewOf maps one ListViews entry (§4.3). It reports false for a scope with
// no mapping.
func viewOf(v *atomicpb.ViewInfo) (repo.View, bool) {
	view := repo.View{
		Name:        v.GetName(),
		Current:     v.GetCurrent(),
		ChangeCount: int(v.GetChangeCount()),
	}
	switch v.GetScope() {
	case atomicpb.ViewScope_VIEW_SCOPE_DRAFT:
		view.Scope = "draft"
	case atomicpb.ViewScope_VIEW_SCOPE_SHARED:
		view.Scope = "shared"
	default:
		return repo.View{}, false
	}
	if v.Parent != nil {
		p := v.GetParent()
		view.Parent = &p
	}
	if v.OwnChangeCount != nil {
		n := int(v.GetOwnChangeCount())
		view.OwnChangeCount = &n
	}
	if v.InheritedChangeCount != nil {
		n := int(v.GetInheritedChangeCount())
		view.InheritedChangeCount = &n
	}
	if v.GetHead() != nil {
		s := stateEncoding.EncodeToString(v.GetHead().GetValue())
		view.State = &s
	}
	return view, true
}

// Remotes calls ListRemotes and returns the configured remotes, in the order
// the sidecar lists them, or an empty, non-nil list when there are none
// (§4.3).
//
// Each URL goes through [repo.ParseRemoteURL]; a remote whose URL it refuses
// has a zero URL. The raw URL, which can hold credentials, is never kept,
// returned, logged or put into an error.
func (r *Repo) Remotes(ctx context.Context) ([]repo.Remote, error) {
	res, err := r.client.sync.ListRemotes(ctx, &atomicpb.ListRemotesRequest{Repository: r.repository()})
	if err != nil {
		return nil, decode(opRemotes, err)
	}
	remotes := make([]repo.Remote, 0, len(res.GetRemotes()))
	for _, rm := range res.GetRemotes() {
		u, err := repo.ParseRemoteURL(rm.GetUrl())
		if err != nil {
			u = repo.ProjectURL{}
		}
		remotes = append(remotes, repo.Remote{Name: rm.GetName(), URL: u, Default: rm.GetDefault()})
	}
	return remotes, nil
}
