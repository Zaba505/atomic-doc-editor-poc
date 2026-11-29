package workspace

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParsePath_osForm checks that a Path keeps filepath.Localize of its input
// as the form #11's Tree calls use.
func TestParsePath_osForm(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"README.md", "docs/guide.md", ".github/workflows/ci.yaml"} {
		p, err := ParsePath(in)
		require.NoError(t, err)
		want, err := filepath.Localize(in)
		require.NoError(t, err)
		require.Equal(t, want, p.os)
		require.Equal(t, in, p.slash)
	}
}
