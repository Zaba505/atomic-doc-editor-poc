package bootstrap_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/config"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

const (
	projectURL = "https://tenant.atomic.storage/workspaces/w/projects/p/code"
	otherURL   = "https://tenant.atomic.storage/workspaces/w/projects/other/code"
)

func mustURL(t *testing.T, s string) repo.ProjectURL {
	t.Helper()
	u, err := repo.ParseProjectURL(s)
	require.NoError(t, err)
	return u
}

func view(name string, changes int) repo.View {
	return repo.View{Name: name, Scope: "shared", ChangeCount: changes}
}

func viewList(views ...repo.View) repo.ViewList {
	return repo.ViewList{SchemaVersion: 1, Source: "local", Views: views}
}

// configNames collects the Name of every *config.Error in err's tree,
// walking both Unwrap() error and Unwrap() []error.
func configNames(err error) []string {
	var names []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if ce, ok := e.(*config.Error); ok {
			names = append(names, ce.Name)
		}
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return names
}
