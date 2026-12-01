package repo

// The status and views of a working copy (sidecar design §4.3). Their shape
// and JSON tags are those of the documents atomic 0.22.1's CLI printed
// (design §3.6), which the editor was first built on; a pointer marks a field
// that may be absent.

// Status is a working copy's status.
type Status struct {
	SchemaVersion   int           `json:"schema_version"`
	RepositoryRoot  string        `json:"repository_root"`
	View            string        `json:"view"`
	State           string        `json:"state"`
	Clean           bool          `json:"clean"` // == len(Entries) == 0; untracked files make it false
	NeedsReindex    bool          `json:"needs_reindex"`
	StaleIndexCount int           `json:"stale_index_count"`
	Entries         []StatusEntry `json:"entries"` // sorted by path
}

// StatusEntry is one path in a [Status].
type StatusEntry struct {
	Path    string  `json:"path"`
	Status  string  `json:"status"` // clean|modified|deleted|untracked|added|pending_untrack|conflicted|type_changed|permissions_changed
	Code    string  `json:"code"`   // M ? A D C …
	Details *string `json:"details"`
}

// ViewList is a working copy's views.
type ViewList struct {
	SchemaVersion  int     `json:"schema_version"`
	Source         string  `json:"source"` // "local" | "remote"
	RepositoryRoot *string `json:"repository_root"`
	Remote         *string `json:"remote"`
	CurrentView    *string `json:"current_view"` // null for remote
	Views          []View  `json:"views"`        // sorted by name
}

// View is one view in a [ViewList].
type View struct {
	Name                 string  `json:"name"`
	Current              bool    `json:"current"`
	Scope                string  `json:"scope"` // "draft" | "shared"
	Parent               *string `json:"parent"`
	ChangeCount          int     `json:"change_count"`
	OwnChangeCount       *int    `json:"own_change_count"`       // null for remote
	InheritedChangeCount *int    `json:"inherited_change_count"` // null for remote
	State                *string `json:"state"`
	SetID                *string `json:"set_id"`
}

// Author is one author of a change.
type Author struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}
