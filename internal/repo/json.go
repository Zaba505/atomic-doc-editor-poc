package repo

// The JSON documents atomic prints that the editor relies on (design §3.6).
// Field names, types and tags follow atomic 0.22.1's output exactly; a pointer
// marks a field atomic prints as null in some documents.

// Status is the document printed by `status --json` (schema_version 1).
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

// ViewList is the document printed by `view list [--remote=<name>] --json`
// (schema_version 1).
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

// LogEntry is one element of the bare array printed by `log --format=json`,
// newest first, which is [] when the log is empty. The array has no
// schema_version.
type LogEntry struct {
	Sequence  int      `json:"sequence"`
	Hash      string   `json:"hash"`
	State     string   `json:"state"`
	Message   *string  `json:"message"`
	Authors   []Author `json:"authors"`
	Timestamp *string  `json:"timestamp"`
	IsTagged  bool     `json:"is_tagged"`
}

// IdentityDoc is the object printed by `identity whoami --format=json` and
// `identity show --format=json -- <name>`. It has no schema_version; show
// also prints created_at, is_default and is_expired, which are ignored.
type IdentityDoc struct {
	Name      string `json:"name"`
	Email     string `json:"email"`
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
	Type      string `json:"type"`
	Usage     string `json:"usage"`
}

// ChangeDoc is the object printed by `change --format=json -- <h>`. It has no
// schema_version and no trailing newline; dependencies, hunks and
// has_provenance are ignored.
type ChangeDoc struct {
	Hash      string   `json:"hash"`
	Message   string   `json:"message"`
	Authors   []Author `json:"authors"`
	Timestamp string   `json:"timestamp"`
}
