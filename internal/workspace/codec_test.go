package workspace_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

func sha(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func TestDecode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, raw string
		eol       workspace.EOL
		bom       bool
		text      string
		readOnly  string
	}{
		{"lf", "a\nb\n", workspace.LF, false, "a\nb\n", ""},
		{"crlf", "a\r\nb\r\n", workspace.CRLF, false, "a\nb\n", ""},
		{"lf no trailing newline", "a\nb", workspace.LF, false, "a\nb", ""},
		{"crlf no trailing newline", "a\r\nb", workspace.CRLF, false, "a\nb", ""},
		{"empty", "", workspace.LF, false, "", ""},
		{"no line ending", "a", workspace.LF, false, "a", ""},
		{"bom crlf", "\xEF\xBB\xBFa\r\n", workspace.CRLF, true, "a\n", ""},
		{"bom only", "\xEF\xBB\xBF", workspace.LF, true, "", ""},
		{"bom lf", "\xEF\xBB\xBFa\n", workspace.LF, true, "a\n", ""},
		{"late bom", "a\xEF\xBB\xBF", workspace.LF, false, "a\uFEFF", ""},
		{"crlf then lf", "a\r\nb\n", workspace.LF, false, "a\nb\n", "mixed line endings"},
		{"lone cr inside", "a\rb", workspace.LF, false, "a\rb", "mixed line endings"},
		{"lone cr at end", "a\r", workspace.LF, false, "a\r", "mixed line endings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := workspace.Decode([]byte(tc.raw))
			require.NoError(t, err)
			require.Equal(t, tc.eol, d.EOL)
			require.Equal(t, tc.bom, d.BOM)
			require.Equal(t, tc.text, d.Text)
			require.Equal(t, tc.readOnly, d.ReadOnly)
			require.Equal(t, sha(tc.raw), d.Base)
			require.Equal(t, int64(len(tc.raw)), d.Size)
			require.Equal(t, workspace.Path{}, d.Path)
		})
	}
}

func TestDecode_base(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, raw, base string
		size            int64
	}{
		{"empty", "", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", 0},
		{"one line", "a\n", "87428fc522803d31065e7bce3cf03fe475096631e5e07bbd7a0fde60c4cf25c7", 2},
		{"bom covers all six bytes", "\xEF\xBB\xBFa\r\n", "ea3948106c12d96eaf84d4bb8be214b194c3442acb99a3005251960b0ec2ba63", 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := workspace.Decode([]byte(tc.raw))
			require.NoError(t, err)
			require.Equal(t, tc.base, d.Base)
			require.Equal(t, tc.size, d.Size)
		})
	}
	d, err := workspace.Decode([]byte("\xEF\xBB\xBFa\r\n"))
	require.NoError(t, err)
	require.NotEqual(t, sha("a\r\n"), d.Base, "Base must cover the BOM")
}

func TestDecode_notText(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"\xff\xfe", "\xc3", "a\x00b"} {
		d, err := workspace.Decode([]byte(raw))
		require.ErrorIs(t, err, workspace.ErrNotText)
		require.Contains(t, err.Error(), "binary or not UTF-8; not editable")
		require.Equal(t, workspace.Document{}, d)
	}
}

func TestEncode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, text string
		eol        workspace.EOL
		bom        bool
		want       string
	}{
		{"lf", "a\nb\n", workspace.LF, false, "a\nb\n"},
		{"crlf", "a\nb\n", workspace.CRLF, false, "a\r\nb\r\n"},
		{"lf bom", "a\n", workspace.LF, true, "\xEF\xBB\xBFa\n"},
		{"crlf bom", "a\n", workspace.CRLF, true, "\xEF\xBB\xBFa\r\n"},
		{"empty bom", "", workspace.LF, true, "\xEF\xBB\xBF"},
		{"empty", "", workspace.CRLF, false, ""},
		{"unknown eol writes lf", "a\nb", workspace.EOL(7), false, "a\nb"},
		{"no normalisation", "a\r\nb", workspace.CRLF, false, "a\r\r\nb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, []byte(tc.want), workspace.Encode(tc.text, tc.eol, tc.bom))
		})
	}
}

func TestNormalizeNewlines(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"a\r\nb", "a\nb"},
		{"a\rb", "a\nb"},
		{"a\r\r\nb", "a\n\nb"},
		{"\r", "\n"},
		{"a\nb\n", "a\nb\n"},
		{"", ""},
	}
	for _, tc := range cases {
		got := workspace.NormalizeNewlines(tc.in)
		require.Equal(t, tc.want, got, "input %q", tc.in)
		require.NotContains(t, got, "\r")
	}
}

// TestRoundTrip checks that every pure-LF and pure-CRLF file, with and without
// a BOM and a trailing newline, and the empty file, is written back byte for
// byte.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	bodies := []string{
		"",
		"a",
		"a\n",
		"a\nb",
		"a\nb\n",
		"a\r\n",
		"a\r\nb",
		"a\r\nb\r\n",
		"\n\n",
		"\r\n\r\n",
		"a\xEF\xBB\xBF\n",
	}
	for _, body := range bodies {
		for _, prefix := range []string{"", "\xEF\xBB\xBF"} {
			raw := prefix + body
			d, err := workspace.Decode([]byte(raw))
			require.NoError(t, err)
			require.Empty(t, d.ReadOnly, "input %q", raw)
			require.Equal(t, []byte(raw), workspace.Encode(d.Text, d.EOL, d.BOM), "input %q", raw)
		}
	}
}
