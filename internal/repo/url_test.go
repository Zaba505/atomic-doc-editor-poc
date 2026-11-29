package repo_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

const (
	plainURL = "https://tenant.atomic.storage/workspaces/w/projects/p/code"
	shape    = "https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>[/code]"
)

func TestParseProjectURL_accepts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
	}{
		{"bare", "https://tenant.atomic.storage/workspaces/w/projects/p", plainURL},
		{"code", "https://tenant.atomic.storage/workspaces/w/projects/p/code", plainURL},
		{"mixed case keeps path", "HTTPS://Tenant.Atomic.Storage/workspaces/W/projects/P/code", "https://tenant.atomic.storage/workspaces/W/projects/P/code"},
		{"port kept", "https://Tenant.Atomic.Storage:8443/workspaces/w/projects/p", "https://tenant.atomic.storage:8443/workspaces/w/projects/p/code"},
		{"empty port dropped", "https://tenant.atomic.storage:/workspaces/w/projects/p", plainURL},
		{"ipv6 port kept", "https://[::1]:8443/workspaces/w/projects/p", "https://[::1]:8443/workspaces/w/projects/p/code"},
		{"ipv6 empty port dropped", "https://[::1]:/workspaces/w/projects/p", "https://[::1]/workspaces/w/projects/p/code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := repo.ParseProjectURL(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, u.String())

			r, err := repo.ParseRemoteURL(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, r.String())
			require.True(t, u.Equal(r))
		})
	}
}

func TestProjectURL_Equal(t *testing.T) {
	t.Parallel()
	parse := func(s string) repo.ProjectURL {
		t.Helper()
		u, err := repo.ParseProjectURL(s)
		require.NoError(t, err)
		return u
	}

	bare := parse("https://tenant.atomic.storage/workspaces/w/projects/p")
	code := parse("https://tenant.atomic.storage/workspaces/w/projects/p/code")
	require.True(t, bare.Equal(code))
	require.True(t, code.Equal(bare))

	upper := parse("HTTPS://Tenant.Atomic.Storage/workspaces/W/projects/P/code")
	lowerHost := parse("https://tenant.atomic.storage/workspaces/W/projects/P/code")
	require.True(t, upper.Equal(lowerHost))
	require.False(t, upper.Equal(code))

	require.True(t, repo.ProjectURL{}.Equal(repo.ProjectURL{}))
	require.False(t, repo.ProjectURL{}.Equal(code))
	require.Equal(t, "", repo.ProjectURL{}.String())
}

func TestParseProjectURL_refuses(t *testing.T) {
	t.Parallel()
	const base = "https://tenant.atomic.storage"
	cases := []struct {
		name, in, wantErr string
	}{
		{"empty", "", "is empty"},
		{"http", "http://tenant.atomic.storage/workspaces/w/projects/p", "scheme other than https"},
		{"no scheme", "tenant.atomic.storage/workspaces/w/projects/p", "does not start with https://"},
		{"no host", "https:///workspaces/w/projects/p", "has no host"},
		{"port without host", "https://:8443/workspaces/w/projects/p", "has no host"},
		{"empty port without host", "https://:/workspaces/w/projects/p", "has no host"},
		{"user", "https://alice@tenant.atomic.storage/workspaces/w/projects/p/code", "userinfo"},
		{"user and password", "https://alice:s3cret@tenant.atomic.storage/workspaces/w/projects/p/code", "userinfo"},
		{"bad escape with password", "https://alice:s3cret@tenant.atomic.storage/workspaces/w/projects/%zz", "userinfo"},
		{"query", base + "/workspaces/w/projects/p?x=1", "query"},
		{"bare query", base + "/workspaces/w/projects/p?", "query"},
		{"fragment", base + "/workspaces/w/projects/p#f", "fragment"},
		{"bare fragment", base + "/workspaces/w/projects/p#", "fragment"},
		{"escaped slash", base + "/workspaces/w%2Fx/projects/p", "'%' in its path"},
		{"trailing slash", base + "/workspaces/w/projects/p/", "path other than"},
		{"extra segment", base + "/workspaces/w/projects/p/code/x", "path other than"},
		{"code trailing slash", base + "/workspaces/w/projects/p/code/", "path other than"},
		{"empty workspace", base + "/workspaces//projects/p", "empty workspace or project"},
		{"workspace only", base + "/workspaces/w", "path other than"},
		{"projects only", base + "/projects/p", "path other than"},
		{"no path", base, "path other than"},
		{"wrong case keyword", base + "/Workspaces/w/projects/p", "path other than"},
		{"bad port", "https://tenant.atomic.storage:x/workspaces/w/projects/p", "not a valid URL"},
		{"space in segment", base + "/workspaces/w x/projects/p", "percent-encode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := repo.ParseProjectURL(tc.in)
			require.Error(t, err)
			require.Equal(t, repo.ProjectURL{}, u)
			require.Contains(t, err.Error(), tc.wantErr)
			require.Contains(t, err.Error(), shape)
			require.NotContains(t, err.Error(), "s3cret")
			require.NotContains(t, err.Error(), "alice")
		})
	}
}

func TestParseRemoteURL_strips(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in string
	}{
		{"user", "https://alice@tenant.atomic.storage/workspaces/w/projects/p/code"},
		{"user and password", "https://alice:s3cret@tenant.atomic.storage/workspaces/w/projects/p/code"},
		{"query and fragment", "https://tenant.atomic.storage/workspaces/w/projects/p/code?x=1#f"},
		{"bare query and fragment", "https://tenant.atomic.storage/workspaces/w/projects/p?#"},
		{"password holding a bad escape", "https://alice:s3%zz@tenant.atomic.storage/workspaces/w/projects/p"},
		{"password holding an at sign", "https://alice:s3@cret@tenant.atomic.storage/workspaces/w/projects/p"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := repo.ParseRemoteURL(tc.in)
			require.NoError(t, err)
			require.Equal(t, plainURL, u.String())
			require.NotContains(t, u.String(), "s3cret")
			require.NotContains(t, u.String(), "@")
			require.NotContains(t, u.String(), "alice")
		})
	}
}

func TestParseRemoteURL_refuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, wantErr string
	}{
		{"empty", "", "is empty"},
		{"http", "http://user:s3cret@tenant.atomic.storage/workspaces/w/projects/p", "scheme other than https"},
		{"bad escape with password", "https://alice:s3cret@tenant.atomic.storage/workspaces/w/projects/%zz", "'%' in its path"},
		{"no host after userinfo", "https://alice:s3cret@/workspaces/w/projects/p", "has no host"},
		{"port without host after userinfo", "https://alice:s3cret@:8443/workspaces/w/projects/p", "has no host"},
		{"bad port with password", "https://alice:s3cret@tenant.atomic.storage:x/workspaces/w/projects/p", "not a valid URL"},
		{"other path with password", "https://alice:s3cret@tenant.atomic.storage/workspaces/w", "path other than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := repo.ParseRemoteURL(tc.in)
			require.Error(t, err)
			require.Equal(t, repo.ProjectURL{}, u)
			require.Contains(t, err.Error(), tc.wantErr)
			require.NotContains(t, err.Error(), "s3cret")
			require.NotContains(t, err.Error(), "alice")
		})
	}
}
