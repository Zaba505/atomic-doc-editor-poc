package repo_test

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// goldenFS holds what atomic 0.22.1 printed, captured by
// scripts/capture-golden.sh. See testdata/v0.22.1/README.md.
//
//go:embed testdata/v0.22.1
var goldenFS embed.FS

const (
	goldenDir     = "testdata/v0.22.1"
	goldenIndex   = goldenDir + "/exit-codes.json"
	goldenVersion = "0.22.1"

	// syntheticPrefix starts the name of every sample that was built from
	// atomic's source rather than captured.
	syntheticPrefix = "synthetic/"
)

// atomicPermalink matches a link to atomic's source at the commit 0.22.1 was
// built from.
var atomicPermalink = regexp.MustCompile(`https://github\.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/[^\s#]+#L\d+(-L\d+)?`)

// anyAtomicBlobLink matches a link to atomic's source at any commit.
var anyAtomicBlobLink = regexp.MustCompile(`https://github\.com/atomicdotdev/atomic/blob/([^/\s]+)/`)

// goldenIndexDoc is exit-codes.json.
type goldenIndexDoc struct {
	Atomic  string                  `json:"atomic"`
	Samples map[string]goldenSample `json:"samples"`
}

type goldenSample struct {
	Exit      int      `json:"exit"`
	Args      []string `json:"args"` // the sanitised argv after the program name
	Synthetic bool     `json:"synthetic"`
}

// goldenExits is every sample the corpus must hold, with its exit code.
var goldenExits = map[string]int{
	"version":                      0,
	"status-clean":                 0,
	"status-dirty":                 0,
	"status-conflicted":            0,
	"status-not-repository":        3,
	"status-locked":                3,
	"status-moved":                 3,
	"view-list":                    0,
	"log-tracked":                  0,
	"log-untracked":                0,
	"log-locked":                   128,
	"log-moved":                    128,
	"log-view-not-found":           128,
	"record":                       0,
	"change":                       0,
	"record-nothing":               1,
	"record-conflict-markers":      1,
	"record-identity-missing":      128,
	"identity-whoami":              0,
	"identity-whoami-none":         0,
	"identity-show":                0,
	"identity-show-missing":        3,
	"remote-v":                     0,
	"remote-v-none":                0,
	"view-create-exists":           1,
	"view-create-too-long":         1,
	"view-create-invalid":          2,
	"parse-unknown-arg":            2,
	"view-switch-not-found":        1,
	"view-switch-unrecorded":       1,
	"add-panic":                    134,
	"push-closed-port":             4,
	"push-bad-identity":            4,
	"push-no-origin":               4,
	"push-http-401":                4,
	"push-http-404":                4,
	"push-http-409":                4,
	"push-http-413":                4,
	"clone-closed-port":            4,
	"clone-http-401":               4,
	"clone-http-404":               4,
	"clone-target-exists":          3,
	"view-list-remote-closed-port": 4,
	"view-list-remote-http-404":    4,

	"synthetic/push-success":           0,
	"synthetic/push-up-to-date":        0,
	"synthetic/push-diverged":          3,
	"synthetic/push-identity-mismatch": 3,
	"synthetic/push-missing-patch":     3,
	"synthetic/push-verify-failed":     4,
	"synthetic/clone-success":          0,
}

func loadGoldenIndex(t *testing.T) goldenIndexDoc {
	t.Helper()
	b, err := goldenFS.ReadFile(goldenIndex)
	require.NoError(t, err)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var idx goldenIndexDoc
	require.NoError(t, dec.Decode(&idx))
	return idx
}

// golden loads a sample as atomic's Result; synthetic names start with "synthetic/".
func golden(t *testing.T, name string) atomiccli.Result {
	t.Helper()
	s, ok := loadGoldenIndex(t).Samples[name]
	require.Truef(t, ok, "no golden sample named %q in %s", name, goldenIndex)
	return atomiccli.Result{
		Stdout:   goldenOutput(t, name, "stdout"),
		Stderr:   goldenOutput(t, name, "stderr"),
		ExitCode: s.Exit,
	}
}

// goldenOutput reads one stream of a sample, without a synthetic sample's
// header.
func goldenOutput(t *testing.T, name, stream string) []byte {
	t.Helper()
	b, err := goldenFS.ReadFile(goldenDir + "/" + name + "." + stream)
	require.NoError(t, err)
	if strings.HasPrefix(name, syntheticPrefix) {
		_, b = splitSyntheticHeader(b)
	}
	return b
}

// splitSyntheticHeader splits the leading lines that start with "# " from
// the rest.
func splitSyntheticHeader(b []byte) (header, body []byte) {
	n := 0
	for bytes.HasPrefix(b[n:], []byte("# ")) {
		i := bytes.IndexByte(b[n:], '\n')
		if i < 0 {
			n = len(b)
			break
		}
		n += i + 1
	}
	return b[:n], b[n:]
}

func TestGoldenCorpus(t *testing.T) {
	t.Parallel()
	idx := loadGoldenIndex(t)

	t.Run("index names the version", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, goldenVersion, idx.Atomic)
	})

	t.Run("index holds exactly the listed samples and their exits", func(t *testing.T) {
		t.Parallel()
		got := make(map[string]int, len(idx.Samples))
		for name, s := range idx.Samples {
			got[name] = s.Exit
		}
		require.Equal(t, goldenExits, got)
	})

	t.Run("every index entry has both files and every file has an entry", func(t *testing.T) {
		t.Parallel()
		files := map[string][]string{}
		err := fs.WalkDir(goldenFS, goldenDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel := strings.TrimPrefix(p, goldenDir+"/")
			switch ext := path.Ext(rel); ext {
			case ".stdout", ".stderr":
				name := strings.TrimSuffix(rel, ext)
				files[name] = append(files[name], ext)
			default:
				require.Contains(t, []string{"exit-codes.json", "README.md"}, rel, "unexpected file in %s", goldenDir)
			}
			return nil
		})
		require.NoError(t, err)

		for name := range idx.Samples {
			require.ElementsMatch(t, []string{".stderr", ".stdout"}, files[name], "sample %s", name)
		}
		for name := range files {
			require.Contains(t, idx.Samples, name, "%s has files but no index entry", name)
		}
	})

	t.Run("synthetic samples are marked and cite atomic at the pinned commit", func(t *testing.T) {
		t.Parallel()
		for name, s := range idx.Samples {
			require.Equal(t, strings.HasPrefix(name, syntheticPrefix), s.Synthetic, "sample %s", name)
			for _, stream := range []string{"stdout", "stderr"} {
				b, err := goldenFS.ReadFile(goldenDir + "/" + name + "." + stream)
				require.NoError(t, err)
				header, body := splitSyntheticHeader(b)
				if !s.Synthetic {
					require.Empty(t, header, "captured sample %s.%s starts with a header line", name, stream)
					continue
				}
				require.Regexp(t, atomicPermalink, string(header), "%s.%s cites no source line at the pinned commit", name, stream)
				for _, m := range anyAtomicBlobLink.FindAllStringSubmatch(string(header), -1) {
					require.Equal(t, "bf9893adb57dccbaa8f7e14277e02d060d74bf53", m[1], "%s.%s cites another commit", name, stream)
				}
				require.NotContains(t, string(body), "github.com/atomicdotdev", "%s.%s cites source below its header", name, stream)
			}
		}
	})

	t.Run("JSON samples hold valid JSON", func(t *testing.T) {
		t.Parallel()
		var checked int
		for name, s := range idx.Samples {
			if s.Exit != 0 || name == "identity-whoami-none" {
				continue
			}
			if !slices.Contains(s.Args, "--json") && !slices.Contains(s.Args, "--format=json") {
				continue
			}
			checked++
			res := golden(t, name)
			require.Truef(t, json.Valid(res.Stdout), "%s stdout is not valid JSON:\n%s", name, res.Stdout)
		}
		require.NotZero(t, checked)
	})

	t.Run("version prints 0.22.1", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "version")
		require.True(t, bytes.HasPrefix(res.Stdout, []byte("atomic "+goldenVersion)), "version stdout: %q", res.Stdout)
	})

	t.Run("status repository roots are under the placeholder", func(t *testing.T) {
		t.Parallel()
		var checked int
		for name := range idx.Samples {
			if !strings.HasPrefix(name, "status-") {
				continue
			}
			res := golden(t, name)
			if len(bytes.TrimSpace(res.Stdout)) == 0 {
				continue
			}
			var doc struct {
				RepositoryRoot *string `json:"repository_root"`
			}
			require.NoError(t, json.Unmarshal(res.Stdout, &doc), "sample %s", name)
			require.NotNil(t, doc.RepositoryRoot, "sample %s has no repository_root", name)
			require.True(t, strings.HasPrefix(*doc.RepositoryRoot, "/tmp/golden/"), "sample %s: repository_root %q", name, *doc.RepositoryRoot)
			checked++
		}
		require.NotZero(t, checked)
	})

	t.Run("args have the editor's argv shape", func(t *testing.T) {
		t.Parallel()
		for name, s := range idx.Samples {
			require.NotEmpty(t, s.Args, "sample %s", name)
			require.Equal(t, "--no-color", s.Args[0], "sample %s", name)
			// D18: subcommand words, then --flags, then "--" before operands.
			inFlags := false
			for _, a := range argsBefore(s.Args[1:], "--") {
				if !strings.HasPrefix(a, "-") {
					require.False(t, inFlags, "sample %s has the word %q after a flag; operands go after \"--\"", name, a)
					continue
				}
				inFlags = true
				require.True(t, strings.HasPrefix(a, "--") && len(a) > 2, "sample %s uses short flag %q", name, a)
			}
		}
		require.Equal(t, []string{"--no-color", "remote", "--verbose"}, idx.Samples["remote-v"].Args)
		require.Equal(t, []string{"--no-color", "remote", "--verbose"}, idx.Samples["remote-v-none"].Args)
		require.Equal(t, []string{"--no-color", "--version"}, idx.Samples["version"].Args)
	})

	t.Run("captured outputs hold no sandbox path", func(t *testing.T) {
		t.Parallel()
		sandbox := regexp.MustCompile(`golden\.[A-Za-z0-9]{6}`)
		for name, s := range idx.Samples {
			res := golden(t, name)
			require.NotRegexp(t, sandbox, string(res.Stdout), "sample %s stdout", name)
			require.NotRegexp(t, sandbox, string(res.Stderr), "sample %s stderr", name)
			require.NotRegexp(t, sandbox, strings.Join(s.Args, "\n"), "sample %s args", name)
		}
	})

	t.Run("synthetic bodies drop the header", func(t *testing.T) {
		t.Parallel()
		res := golden(t, "synthetic/push-success")
		require.Equal(t, 0, res.ExitCode)
		require.True(t, bytes.HasPrefix(res.Stdout, []byte("Pushing to origin (")), "stdout: %q", res.Stdout)
		require.True(t, bytes.HasPrefix(res.Stderr, []byte("✓ Connected\n")), "stderr: %q", res.Stderr)
	})
}

// argsBefore returns the args before the first sep, or all of them.
func argsBefore(args []string, sep string) []string {
	if i := slices.Index(args, sep); i >= 0 {
		return args[:i]
	}
	return args
}
