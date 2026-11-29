package repo_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

func TestValidNewViewName(t *testing.T) {
	t.Parallel()
	accepted := []string{"a", "A1", "feature-x", "my_view", "v1.2", "a-", "a_", "a" + strings.Repeat("b", 99)}
	for _, name := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, repo.ValidNewViewName(name))
		})
	}

	// The tab, the é and the leading '-' are names atomic's own local rules
	// accept (design §8.2).
	refused := []string{"", "a\tb", "é", "café", "-a", ".a", "_a", "a.", "a..b", "a b", "a/b", "a:b", "a" + strings.Repeat("b", 100)}
	for _, name := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			err := repo.ValidNewViewName(name)
			require.ErrorIs(t, err, repo.ErrInvalidViewName)
		})
	}
}

func TestValidNewViewName_lengths(t *testing.T) {
	t.Parallel()
	require.Len(t, "a"+strings.Repeat("b", 99), 100)
	require.Len(t, "a"+strings.Repeat("b", 100), 101)
}
