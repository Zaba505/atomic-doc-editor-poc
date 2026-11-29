package workspace_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

func TestParsePath_accepts(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, in string }{
		{"root file", "README.md"},
		{"nested file", "docs/guide.md"},
		{"atomicignore", ".atomicignore"},
		{"gitignore", ".gitignore"},
		{"github dir", ".github/workflows/ci.yaml"},
		{"git suffix", "a.git"},
		{"deep vault child", "docs/.vault/x"},
		{"deep vault", "docs/.vault"},
		{"inner dash", "a-b/c"},
		{"temp suffix without tilde", "notes.atomic-doc-editor"},
		{"exactly 4096 bytes", strings.Repeat("a", 4096)},
		{"exactly 4096 bytes nested", strings.Repeat("a/", 2047) + "bc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := workspace.ParsePath(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.in, p.String())
		})
	}
}

func TestParsePath_refuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in string
		want     error
	}{
		{"empty", "", workspace.ErrInvalidPath},
		{"dot", ".", workspace.ErrInvalidPath},
		{"absolute", "/abs", workspace.ErrInvalidPath},
		{"dotdot inside", "a/../b", workspace.ErrInvalidPath},
		{"dotdot leading", "../x", workspace.ErrInvalidPath},
		{"dot leading", "./a", workspace.ErrInvalidPath},
		{"empty element", "a//b", workspace.ErrInvalidPath},
		{"trailing slash", "a/", workspace.ErrInvalidPath},
		{"leading dash", "-rf", workspace.ErrInvalidPath},
		{"nested dash", "a/-b", workspace.ErrInvalidPath},
		{"dash before hidden", ".git/-x", workspace.ErrInvalidPath},
		{"nul byte", "a\x00b", workspace.ErrInvalidPath},
		{"4097 bytes", strings.Repeat("a", 4097), workspace.ErrInvalidPath},
		{"4097 bytes hidden", ".git/" + strings.Repeat("a", 4092), workspace.ErrInvalidPath},

		{"atomic", ".atomic", workspace.ErrHidden},
		{"atomic config", ".atomic/config.toml", workspace.ErrHidden},
		{"nested atomic config", "a/.atomic/config.toml", workspace.ErrHidden},
		{"upper atomic", ".ATOMIC/config.toml", workspace.ErrHidden},
		{"nested git", "sub/.git/config", workspace.ErrHidden},
		{"mixed case git", ".Git/HEAD", workspace.ErrHidden},
		{"sandbox", "x/.atomic-sandbox", workspace.ErrHidden},
		{"sandbox dir", "x/.atomic-sandbox.d/y", workspace.ErrHidden},
		{"vault", ".vault", workspace.ErrHidden},
		{"vault child", ".vault/x", workspace.ErrHidden},
		{"mixed case vault", ".Vault/x", workspace.ErrHidden},
		{"temp file", ".notes.md.atomic-doc-editor~", workspace.ErrHidden},
		{"upper temp file", "a/.b.ATOMIC-DOC-EDITOR~", workspace.ErrHidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := workspace.ParsePath(tc.in)
			require.ErrorIs(t, err, tc.want)
			other := workspace.ErrHidden
			if tc.want == workspace.ErrHidden {
				other = workspace.ErrInvalidPath
			}
			require.NotErrorIs(t, err, other)
			require.Equal(t, workspace.Path{}, p)
			if len(tc.in) > 1 {
				require.NotContains(t, err.Error(), tc.in, "the error repeats the path")
			}
		})
	}
}

func TestPath_zeroValue(t *testing.T) {
	t.Parallel()
	require.Equal(t, "", workspace.Path{}.String())
}
