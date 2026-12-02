// Package setup is the editor's vocabulary for setting up the sidecar at
// runtime (sidecar design §12): the sidecar's phase, the workspaces,
// projects and remote views it lists, the project and view it cloned, and
// the typed errors its setup service ends in.
//
// Nothing here speaks gRPC. internal/atomicrpc translates the setup service
// into these terms (§12.8), so the packages that consume them, such as the
// setup pages, can be tested against fakes.
package setup

import (
	"strconv"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// Phase is where the sidecar is in its setup (sidecar design §12.3). The
// zero value is none of them.
type Phase int

// The sidecar's phases.
const (
	Unconfigured Phase = iota + 1 // no working copy yet: the picker is shown
	Cloning                       // a clone is running
	Ready                         // the working copy exists: the editor can open it
)

// String returns the constant's name, such as "Cloning", or "Phase(<n>)"
// for a value that is none of them.
func (p Phase) String() string {
	switch p {
	case Unconfigured:
		return "Unconfigured"
	case Cloning:
		return "Cloning"
	case Ready:
		return "Ready"
	}
	return "Phase(" + strconv.Itoa(int(p)) + ")"
}

// State is the sidecar's setup state, from GetSetupState or StartClone.
type State struct {
	Phase       Phase
	WorkingCopy string    // the working copy's absolute path in the sidecar, ATOMICD_REPOSITORY
	Choice      *Choice   // the project and view: set while Cloning and once Ready
	LastFailure *Failure  // why the last clone failed: set only while Unconfigured, after one did
	Progress    *Progress // set only while Cloning
}

// Choice is the project and view a clone was started for, or that the
// working copy holds.
type Choice struct {
	Workspace, Project, View string
	// ProjectURL is the project's URL, from repo.ParseRemoteURL. It is the
	// zero value while Cloning, because the sidecar reads it from the cloned
	// working copy's origin, and once Ready if that origin is missing.
	ProjectURL repo.ProjectURL
}

// Failure is why a clone failed. A failed clone is never an error of a
// call: StartClone has already returned, and the failure arrives in the
// state that follows.
type Failure struct {
	Reason  Reason
	Message string // for the UI only
}

// Progress is how far a running clone has got.
type Progress struct {
	Step                      string
	ChangesDone, ChangesTotal uint64
}

// Server is the atomic.storage server the sidecar lists from, and who it is
// there.
type Server struct {
	URL      string // the server profile's URL
	Org      string // the org's slug
	Identity string // the name of the sidecar's identity
}

// Workspace is one workspace of the sidecar's org.
type Workspace struct {
	Slug, Name, Visibility string
}

// Project is one project of a workspace.
type Project struct {
	Slug, Name  string
	DefaultView string
	Visibility  string
	Description string // empty when the project has none
}

// RemoteView is one view of a project on atomic.storage.
type RemoteView struct {
	Name        string
	Scope       string // "shared" or "draft"
	Parent      string // empty when the view has none
	ChangeCount uint64
}
