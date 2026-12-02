// Package bootstrap is the editor's check of the working copy (sidecar design
// §4.5, as changed by §12.8): once the sidecar is Ready, the editor asks it
// whether the working directory is an Atomic working copy with an origin,
// and that origin is the project the editor shows.
//
// [Verify] never clones: the sidecar does that during setup (SD16 to SD19).
// Everything outside the process comes in as an argument: the sidecar as a
// [Sidecar].
package bootstrap

import (
	"github.com/z5labs/bedrock/config"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// settingWorkDir is the one setting a config error can name.
const settingWorkDir = "DOCEDIT_WORKDIR"

// Want is the working copy the settings ask for.
type Want struct {
	Dir string // DOCEDIT_WORKDIR, absolute and clean
}

// Outcome is what [Verify] found.
type Outcome struct {
	Cloned   bool            // always false: the editor never clones (D20)
	Project  repo.ProjectURL // origin's URL: the project the editor shows
	View     string          // the current view
	Views    repo.ViewList   // the local views
	Warnings []string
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
