//go:build interop

package repo_test

// The real-CLI integration suite (docs/design.md §9). It runs every local
// operation of this package against the atomic binary on the test's own PATH,
// in throwaway directories, through the real atomiccli.Client and OSRunner.
//
// Run it with:
//
//	go test -race -tags interop -run '^TestInterop_' ./internal/repo/
//
// It is offline: the only address it names is a closed port on 127.0.0.1, and
// atomic's HOME and ATOMIC_CONFIG_DIR are always under t.TempDir(), so
// ~/.atomic is never read. When atomic is not on PATH the suite fails rather
// than passing vacuously.

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

const (
	// interopTimeout bounds every single atomic command.
	interopTimeout = time.Minute

	// interopClosedURL is a project on port 1 of 127.0.0.1, which nothing
	// listens on. The suite never opens a socket of its own.
	interopClosedURL = "https://127.0.0.1:1/workspaces/w/projects/p"
)

// interopHeader is line 1 of a record's stdout; its group is the prefix.
var interopHeader = regexp.MustCompile(`^\[[^\]]+ \d+/([A-Z2-7]{8,52})\] `)

// atomicBin is the atomic the suite runs, and the PATH it was found on.
type atomicBin struct{ bin, path string }

// findAtomic is the suite's edge: the only place it reads the test process's
// environment or the real filesystem's metadata.
func findAtomic(t *testing.T) atomicBin {
	t.Helper()
	path := os.Getenv("PATH")
	bin, err := atomiccli.LookPath(path, "atomic", os.Stat)
	require.NoError(t, err, "the interop suite needs atomic %s on PATH", goldenVersion)
	return atomicBin{bin: bin, path: path}
}

// interopCtx is the context of one atomic command.
func interopCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), interopTimeout)
	t.Cleanup(cancel)
	return ctx
}

// sandbox is one HOME and ATOMIC_CONFIG_DIR under its own t.TempDir(), and the
// Client that runs atomic with them.
type sandbox struct {
	t      *testing.T
	dir    string   // the temporary directory itself
	tmp    *os.Root // opened on dir
	home   string
	client *atomiccli.Client
}

func newSandbox(t *testing.T, a atomicBin) *sandbox {
	t.Helper()
	dir := t.TempDir()
	tmp, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { tmp.Close() })
	require.NoError(t, tmp.Mkdir("home", 0o700))
	require.NoError(t, tmp.Mkdir("config", 0o700))
	home := filepath.Join(dir, "home")

	env, err := atomiccli.ChildEnv(bedrock.NewStaticEnvironment(map[string]string{
		"HOME":              home,
		"ATOMIC_CONFIG_DIR": filepath.Join(dir, "config"),
		"ATOMIC_LOG":        "off",
		"PATH":              a.path,
	}))
	require.NoError(t, err)
	client, err := atomiccli.NewClient(atomiccli.OSRunner{WaitDelay: 10 * time.Second, MaxOutput: 16 << 20}, a.bin, env)
	require.NoError(t, err)
	return &sandbox{t: t, dir: dir, tmp: tmp, home: home, client: client}
}

// run runs a command that must succeed, in dir.
func (s *sandbox) run(dir string, cmd atomiccli.Command) atomiccli.Result {
	s.t.Helper()
	res, err := s.client.Run(interopCtx(s.t), dir, cmd)
	require.NoError(s.t, err, "atomic %v\nstdout: %s\nstderr: %s", cmd.Sub, res.Stdout, res.Stderr)
	return res
}

// identity creates the identity name, with the email name@example.invalid.
func (s *sandbox) identity(name string, isDefault bool) {
	s.t.Helper()
	flags := []string{"--email=" + name + "@example.invalid"}
	if isDefault {
		flags = append(flags, "--set-default")
	}
	s.run(s.home, atomiccli.Command{Sub: []string{"identity", "new"}, Flags: flags, Operands: []string{name}})
}

// workingCopy is one repository in a sandbox.
type workingCopy struct {
	dir  string
	root *os.Root
	repo *repo.Repo
}

// mkdir makes the directory rel inside the sandbox and opens a Root on it.
func (s *sandbox) mkdir(rel string) (string, *os.Root) {
	s.t.Helper()
	require.NoError(s.t, s.tmp.MkdirAll(rel, 0o755))
	root, err := s.tmp.OpenRoot(rel)
	require.NoError(s.t, err)
	s.t.Cleanup(func() { root.Close() })
	return filepath.Join(s.dir, rel), root
}

// initRepo makes work/<name> and runs `init` in it.
func (s *sandbox) initRepo(name string) workingCopy {
	s.t.Helper()
	dir, root := s.mkdir(filepath.Join("work", name))
	s.run(dir, atomiccli.Command{Sub: []string{"init"}, Flags: []string{"--no-vault"}})
	r, err := repo.Open(s.client, dir)
	require.NoError(s.t, err)
	return workingCopy{dir: dir, root: root, repo: r}
}

func (s *sandbox) add(wc workingCopy, paths ...string) {
	s.t.Helper()
	s.run(wc.dir, atomiccli.Command{Sub: []string{"add"}, Operands: paths})
}

func (s *sandbox) remoteAdd(wc workingCopy, isDefault bool, name, url string) {
	s.t.Helper()
	var flags []string
	if isDefault {
		flags = []string{"--default"}
	}
	s.run(wc.dir, atomiccli.Command{Sub: []string{"remote", "add"}, Flags: flags, Operands: []string{name, url}})
}

func writeFile(t *testing.T, root *os.Root, name, text string) {
	t.Helper()
	require.NoError(t, root.WriteFile(name, []byte(text), 0o644))
}

func (s *sandbox) status(wc workingCopy) repo.Status {
	s.t.Helper()
	st, err := wc.repo.Status(interopCtx(s.t))
	require.NoError(s.t, err)
	return st
}

func (s *sandbox) record(wc workingCopy, identity, message string, paths ...string) repo.Change {
	s.t.Helper()
	ch, err := wc.repo.Record(interopCtx(s.t), repo.RecordRequest{Identity: identity, Message: message, Paths: paths})
	require.NoError(s.t, err)
	return ch
}

func entryFor(st repo.Status, path string) (repo.StatusEntry, bool) {
	i := slices.IndexFunc(st.Entries, func(e repo.StatusEntry) bool { return e.Path == path })
	if i < 0 {
		return repo.StatusEntry{}, false
	}
	return st.Entries[i], true
}

func viewNamed(t *testing.T, l repo.ViewList, name string) repo.View {
	t.Helper()
	i := slices.IndexFunc(l.Views, func(v repo.View) bool { return v.Name == name })
	require.GreaterOrEqual(t, i, 0, "no view %q in %+v", name, l.Views)
	return l.Views[i]
}

// requireKind asserts that err is an *repo.Error of kind k.
func requireKind(t *testing.T, k repo.Kind, err error) *repo.Error {
	t.Helper()
	var re *repo.Error
	require.ErrorAs(t, err, &re)
	require.Equal(t, k, re.Kind, "error %v, message %q", re, re.Message)
	return re
}

func TestInterop_Identity(t *testing.T) {
	t.Parallel()
	a := findAtomic(t)
	s := newSandbox(t, a)
	s.identity("alice", true)
	s.identity("bob", false)
	r, err := repo.Open(s.client, s.home)
	require.NoError(t, err)

	id, err := r.Whoami(interopCtx(t))
	require.NoError(t, err)
	require.Equal(t, "alice", id.Name)
	require.Equal(t, "alice@example.invalid", id.Email)

	bob, err := r.IdentityByName(interopCtx(t), "bob")
	require.NoError(t, err)
	require.Equal(t, "bob", bob.Name)
	require.Equal(t, "bob@example.invalid", bob.Email)
	require.NotEqual(t, id.ID, bob.ID)

	_, err = r.IdentityByName(interopCtx(t), "nosuch")
	require.ErrorIs(t, err, repo.ErrIdentityNotFound)

	v, err := repo.ReadVersion(interopCtx(t), s.client, s.home)
	require.NoError(t, err)
	require.Equal(t, repo.Version{Major: 0, Minor: 22, Patch: 1}, v)
	require.True(t, v.Tested())

	empty := newSandbox(t, a)
	er, err := repo.Open(empty.client, empty.home)
	require.NoError(t, err)
	_, err = er.Whoami(interopCtx(t))
	require.ErrorIs(t, err, repo.ErrNoIdentity)
}

func TestInterop_Record(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, findAtomic(t))
	s.identity("alice", true)
	s.identity("bob", false)
	wc := s.initRepo("main")
	require.Equal(t, "dev", s.status(wc).View)

	writeFile(t, wc.root, "a.txt", "alpha\n")
	writeFile(t, wc.root, "b.txt", "bravo\n")
	writeFile(t, wc.root, "c.txt", "charlie\n")
	s.add(wc, "a.txt", "b.txt", "c.txt")

	ch := s.record(wc, "bob", "interop", "a.txt", "b.txt")
	require.Len(t, ch.Hash, 52)
	require.Contains(t, ch.Authors, repo.Author{Name: "bob", Email: "bob@example.invalid"})

	// Only the selected paths are recorded; c.txt, added but not selected,
	// is untracked again (design §5.3).
	st := s.status(wc)
	_, ok := entryFor(st, "a.txt")
	require.False(t, ok, "a.txt still has a status entry: %+v", st.Entries)
	_, ok = entryFor(st, "b.txt")
	require.False(t, ok, "b.txt still has a status entry: %+v", st.Entries)
	c, ok := entryFor(st, "c.txt")
	require.True(t, ok, "c.txt has no status entry: %+v", st.Entries)
	require.Equal(t, "untracked", c.Status)

	tracked, err := wc.repo.Tracked(interopCtx(t), "a.txt")
	require.NoError(t, err)
	require.True(t, tracked)
	tracked, err = wc.repo.Tracked(interopCtx(t), "c.txt")
	require.NoError(t, err)
	require.False(t, tracked)

	writeFile(t, wc.root, "a.txt", "alpha, again\n")
	writeFile(t, wc.root, "b.txt", "bravo, again\n")
	s.record(wc, "bob", "only a", "a.txt")
	st = s.status(wc)
	_, ok = entryFor(st, "a.txt")
	require.False(t, ok, "a.txt still has a status entry: %+v", st.Entries)
	b, ok := entryFor(st, "b.txt")
	require.True(t, ok, "b.txt has no status entry: %+v", st.Entries)
	require.Equal(t, "modified", b.Status)
}

func TestInterop_Views(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, findAtomic(t))
	s.identity("alice", true)
	wc := s.initRepo("main")
	writeFile(t, wc.root, "a.txt", "alpha\n")
	s.add(wc, "a.txt")
	s.record(wc, "alice", "base", "a.txt")

	views, err := wc.repo.Views(interopCtx(t))
	require.NoError(t, err)
	dev := viewNamed(t, views, "dev")
	require.True(t, dev.Current)
	require.Equal(t, "shared", dev.Scope)
	require.Nil(t, dev.Parent)

	require.NoError(t, wc.repo.CreateView(interopCtx(t), "feature", "dev"))
	views, err = wc.repo.Views(interopCtx(t))
	require.NoError(t, err)
	feature := viewNamed(t, views, "feature")
	require.Equal(t, "draft", feature.Scope)
	require.NotNil(t, feature.Parent)
	require.Equal(t, "dev", *feature.Parent)
	require.False(t, feature.Current)
	require.True(t, viewNamed(t, views, "dev").Current)

	require.NoError(t, wc.repo.SwitchView(interopCtx(t), "feature"))
	require.Equal(t, "feature", s.status(wc).View)

	// A workspace write, then Status.
	ws, err := workspace.New(wc.root, 1<<20, 20000)
	require.NoError(t, err)
	p, err := workspace.ParsePath("a.txt")
	require.NoError(t, err)
	doc, err := ws.Read(p)
	require.NoError(t, err)
	_, err = ws.Write(p, doc.Base, "changed\n")
	require.NoError(t, err)
	require.Contains(t, s.status(wc).Entries, repo.StatusEntry{Path: "a.txt", Status: "modified", Code: "M"})

	// The dirty switch is refused and changes nothing.
	err = wc.repo.SwitchView(interopCtx(t), "dev")
	requireKind(t, repo.UnrecordedChanges, err)
	require.Equal(t, "feature", s.status(wc).View)
	got, err := wc.root.ReadFile("a.txt")
	require.NoError(t, err)
	require.Equal(t, "changed\n", string(got))
}

func TestInterop_Remotes(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, findAtomic(t))
	wc := s.initRepo("main")

	remotes, err := wc.repo.Remotes(interopCtx(t))
	require.NoError(t, err)
	require.Empty(t, remotes)

	const originURL = "https://tenant.atomic.storage/workspaces/w/projects/p/code"
	s.remoteAdd(wc, false, "origin", originURL)
	remotes, err = wc.repo.Remotes(interopCtx(t))
	require.NoError(t, err)
	require.Len(t, remotes, 1)
	require.Equal(t, "origin", remotes[0].Name)
	want, err := repo.ParseProjectURL(originURL)
	require.NoError(t, err)
	require.True(t, want.Equal(remotes[0].URL), "origin's URL is %q, want %q", remotes[0].URL, want)

	s.remoteAdd(wc, false, "other", "https://user@tenant.atomic.storage/workspaces/w/projects/q")
	remotes, err = wc.repo.Remotes(interopCtx(t))
	require.NoError(t, err)
	require.Len(t, remotes, 2)
	i := slices.IndexFunc(remotes, func(r repo.Remote) bool { return r.Name == "other" })
	require.GreaterOrEqual(t, i, 0, "no remote named other in %+v", remotes)
	require.NotContains(t, remotes[i].URL.String(), "user@")
	require.Equal(t, "https://tenant.atomic.storage/workspaces/w/projects/q/code", remotes[i].URL.String())
}

func TestInterop_ClosedPort(t *testing.T) {
	t.Parallel()
	s := newSandbox(t, findAtomic(t))
	s.identity("alice", true)
	project, err := repo.ParseProjectURL(interopClosedURL)
	require.NoError(t, err)

	err = repo.Clone(interopCtx(t), s.client, repo.CloneRequest{
		Project:        project,
		View:           "dev",
		Parent:         s.dir,
		Dir:            filepath.Join(s.dir, "clone"),
		RequestTimeout: 5 * time.Second,
	})
	re := requireKind(t, repo.Offline, err)
	require.NotEmpty(t, re.Stages)
	_, err = s.tmp.Lstat("clone")
	require.ErrorIs(t, err, fs.ErrNotExist)

	wc := s.initRepo("main")
	writeFile(t, wc.root, "a.txt", "alpha\n")
	s.add(wc, "a.txt")
	s.record(wc, "alice", "base", "a.txt")
	s.remoteAdd(wc, false, "origin", interopClosedURL)

	_, err = wc.repo.RemoteViews(interopCtx(t), "origin")
	requireKind(t, repo.Offline, err)

	_, err = wc.repo.Push(interopCtx(t), repo.PushRequest{
		Remote:         "origin",
		View:           "dev",
		Identity:       "alice",
		RequestTimeout: 5 * time.Second,
	})
	requireKind(t, repo.Offline, err)
}

// goldenRun reproduces golden samples in one sandbox, whose directory stands
// in for the samples' /tmp/golden.
type goldenRun struct {
	t     *testing.T
	s     *sandbox
	idx   goldenIndexDoc
	kinds map[string]repo.Kind // the Kind each refusal sample is known to be
	done  map[string]bool
}

// command turns a sample's args into the Command that Client turns back into
// them: words, then flags, then the operands after "--".
func command(t *testing.T, args []string) atomiccli.Command {
	t.Helper()
	require.NotEmpty(t, args)
	require.Equal(t, "--no-color", args[0])
	var cmd atomiccli.Command
	rest := args[1:]
	for len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		cmd.Sub = append(cmd.Sub, rest[0])
		rest = rest[1:]
	}
	for len(rest) > 0 && rest[0] != "--" {
		cmd.Flags = append(cmd.Flags, rest[0])
		rest = rest[1:]
	}
	if len(rest) > 0 {
		cmd.Operands = slices.Clone(rest[1:])
	}
	return cmd
}

// reproduce runs sample name's own command again with c, in dir, and checks
// that it exits as the sample did. In its args, /tmp/golden becomes the
// sandbox's directory, and each old, new pair in subst is replaced too.
//
// Each old in subst must occur in the sample's args, so that a re-captured
// sample can never run with a value, such as a port, that the suite did not
// mean to send. reproduce also returns the args after substitution.
//
// A refusal must classify, live and in the sample, to the Kind listed for it
// in g.kinds. A JSON document must have exactly the sample's set of object
// keys at every depth; its values are not compared. The caller checks that a document decodes, with [replay], using
// the argv reproduce returns.
func (g *goldenRun) reproduce(c *atomiccli.Client, name, dir string, subst ...string) (atomiccli.Result, []string) {
	t := g.t
	t.Helper()
	sample, ok := g.idx.Samples[name]
	require.True(t, ok, "no golden sample named %q", name)
	require.False(t, g.done[name], "sample %s reproduced twice", name)
	g.done[name] = true

	require.Zero(t, len(subst)%2, "subst holds an old without a new")
	for i := 0; i < len(subst); i += 2 {
		old := subst[i]
		require.True(t, slices.ContainsFunc(sample.Args, func(a string) bool { return strings.Contains(a, old) }),
			"sample %s: no arg holds %q", name, old)
	}
	r := strings.NewReplacer(append([]string{"/tmp/golden", g.s.dir}, subst...)...)
	args := make([]string, len(sample.Args))
	for i, a := range sample.Args {
		args[i] = r.Replace(a)
	}
	cmd := command(t, args)

	res, err := c.Run(interopCtx(t), dir, cmd)
	if err != nil {
		var exitErr *atomiccli.ExitError
		require.ErrorAs(t, err, &exitErr, "sample %s: atomic did not run", name)
	}
	require.Equal(t, sample.Exit, res.ExitCode, "sample %s\nstdout: %s\nstderr: %s", name, res.Stdout, res.Stderr)

	if sample.Exit != 0 {
		kind, ok := g.kinds[name]
		require.True(t, ok, "sample %s is a refusal with no Kind listed for it", name)
		// Classify reads only the exit code from the error, so the golden's
		// ExitError needs nothing else.
		want := repo.Classify(name, golden(t, name), &atomiccli.ExitError{Sub: cmd.Sub, Code: sample.Exit})
		require.Equal(t, kind, want.Kind, "sample %s: the golden itself classifies as %v", name, want.Kind)
		got := repo.Classify(name, res, err)
		require.Equal(t, kind, got.Kind, "sample %s: message %q", name, got.Message)
		return res, args
	}
	// A JSON command can still print something else: `identity whoami` with no
	// default identity prints a warning, not a document. Only a sample whose
	// own stdout is JSON has keys to compare.
	isJSON := slices.Contains(args, "--json") || slices.Contains(args, "--format=json")
	if want := golden(t, name).Stdout; isJSON && json.Valid(want) {
		require.Equal(t, jsonKeys(t, golden(t, name).Stdout), jsonKeys(t, res.Stdout), "sample %s: the keys differ", name)
	}
	return res, args
}

// jsonKeys is the set of object keys in b at every depth, as paths such as
// ".entries[].path".
func jsonKeys(t *testing.T, b []byte) []string {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(b, &v), "not JSON: %s", b)
	set := map[string]bool{}
	collectKeys(v, "", set)
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func collectKeys(v any, at string, set map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			p := at + "." + k
			set[p] = true
			collectKeys(e, p, set)
		}
	case []any:
		for _, e := range v {
			collectKeys(e, at+"[]", set)
		}
	}
}

// replay returns a Repo whose atomic answers each (argv, result) pair in
// turn, so that what the installed binary printed goes through the same
// decoder a real call uses, and the Script that checks the Repo sent exactly
// that argv.
func replay(t *testing.T, dir string, steps ...atomicclitest.Step) (*repo.Repo, *atomiccli.Client, *atomicclitest.Script) {
	t.Helper()
	script := atomicclitest.New(steps...)
	c, err := atomiccli.NewClient(script, "/replay/atomic", []string{})
	require.NoError(t, err)
	r, err := repo.Open(c, dir)
	require.NoError(t, err)
	return r, c, script
}

func step(args []string, res atomiccli.Result) atomicclitest.Step {
	return atomicclitest.Step{Args: args, Result: res}
}

// withoutCoreDumps runs f with the soft core-file limit at zero, as
// capture-golden.sh's `ulimit -c 0` does, so that atomic's abort leaves no
// core file behind.
func withoutCoreDumps(t *testing.T, f func()) {
	t.Helper()
	var old syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_CORE, &old))
	none := old
	none.Cur = 0
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_CORE, &none))
	defer func() { require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_CORE, &old)) }()
	f()
}

// TestInterop_Goldens runs the commands of the golden samples again, in the
// order and the states scripts/capture-golden.sh made them in, and checks
// that the installed binary still answers as the samples say.
//
// It is not parallel: add-panic lowers the whole process's core-file limit,
// and a sequential test finishes before any parallel one starts.
func TestInterop_Goldens(t *testing.T) {
	a := findAtomic(t)
	s := newSandbox(t, a)
	g := &goldenRun{t: t, s: s, idx: loadGoldenIndex(t), done: map[string]bool{}, kinds: map[string]repo.Kind{
		"status-not-repository":        repo.NotRepository,
		"status-moved":                 repo.MovedWorkingCopy,
		"log-moved":                    repo.MovedWorkingCopy,
		"log-view-not-found":           repo.Internal,
		"record-nothing":               repo.NothingToRecord,
		"record-conflict-markers":      repo.ConflictMarkers,
		"record-identity-missing":      repo.IdentityMissing,
		"identity-show-missing":        repo.IdentityMissing,
		"view-create-exists":           repo.ViewExists,
		"view-create-too-long":         repo.InvalidArgument,
		"view-create-invalid":          repo.InvalidArgument,
		"parse-unknown-arg":            repo.InvalidArgument,
		"view-switch-not-found":        repo.ViewNotFound,
		"view-switch-unrecorded":       repo.UnrecordedChanges,
		"add-panic":                    repo.Panic,
		"push-no-origin":               repo.RemoteNotConfigured,
		"push-closed-port":             repo.Offline,
		"push-bad-identity":            repo.IdentityMissing,
		"view-list-remote-closed-port": repo.Offline,
		"clone-closed-port":            repo.Offline,
		"clone-target-exists":          repo.TargetExists,
	}}
	require.Equal(t, goldenVersion, g.idx.Atomic)

	// skipped are the samples this suite cannot make offline on its own.
	const (
		needsLock = "needs #26's flock helper to hold the repository's lock"
		needsStub = "needs #26's stub server to answer with this HTTP status"
	)
	skipped := map[string]string{
		"status-locked":             needsLock,
		"log-locked":                needsLock,
		"push-http-401":             needsStub,
		"push-http-404":             needsStub,
		"push-http-409":             needsStub,
		"push-http-413":             needsStub,
		"clone-http-401":            needsStub,
		"clone-http-404":            needsStub,
		"view-list-remote-http-404": needsStub,
	}

	// The version.
	res, args := g.reproduce(s.client, "version", s.home)
	r, c, script := replay(t, s.home, step(args, res))
	v, err := repo.ReadVersion(interopCtx(t), c, s.home)
	require.NoError(t, err)
	require.Equal(t, repo.Version{Major: 0, Minor: 22, Patch: 1}, v)
	require.NoError(t, script.Done())

	// Identities.
	s.identity("golden", true)

	none := newSandbox(t, a)
	res, args = g.reproduce(none.client, "identity-whoami-none", none.home)
	r, _, script = replay(t, none.home, step(args, res))
	_, err = r.Whoami(interopCtx(t))
	require.ErrorIs(t, err, repo.ErrNoIdentity)
	require.NoError(t, script.Done())

	res, args = g.reproduce(s.client, "identity-whoami", s.home)
	r, _, script = replay(t, s.home, step(args, res))
	id, err := r.Whoami(interopCtx(t))
	require.NoError(t, err)
	require.Equal(t, "golden", id.Name)
	require.NoError(t, script.Done())

	res, args = g.reproduce(s.client, "identity-show", s.home)
	r, _, script = replay(t, s.home, step(args, res))
	id, err = r.IdentityByName(interopCtx(t), "golden")
	require.NoError(t, err)
	require.Equal(t, "golden", id.Name)
	require.NoError(t, script.Done())

	g.reproduce(s.client, "identity-show-missing", s.home)

	// No repository.
	norepo, _ := s.mkdir(filepath.Join("work", "norepo"))
	g.reproduce(s.client, "status-not-repository", norepo)

	// The main working copy.
	main := s.initRepo("main")
	writeFile(t, main.root, "a.txt", "alpha\n")
	writeFile(t, main.root, "b.txt", "bravo\n")
	s.add(main, "a.txt", "b.txt")

	recRes, recArgs := g.reproduce(s.client, "record", main.dir)
	m := interopHeader.FindSubmatch(recRes.Stdout)
	require.NotNil(t, m, "record printed no header: %s", recRes.Stdout)
	changeArgs := g.idx.Samples["change"].Args
	chgRes, chgArgs := g.reproduce(s.client, "change", main.dir, changeArgs[len(changeArgs)-1], string(m[1]))
	r, _, script = replay(t, main.dir, step(recArgs, recRes), step(chgArgs, chgRes))
	ch, err := r.Record(interopCtx(t), repo.RecordRequest{
		Identity: "golden",
		Message:  "golden sample\n[dev 1/AAAAAAAAAAAA] not a header",
		Paths:    []string{"a.txt", "b.txt"},
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(ch.Hash, string(m[1])))
	require.NoError(t, script.Done())

	res, args = g.reproduce(s.client, "status-clean", main.dir)
	r, _, script = replay(t, main.dir, step(args, res))
	st, err := r.Status(interopCtx(t))
	require.NoError(t, err)
	require.True(t, st.Clean)
	require.NoError(t, script.Done())

	g.reproduce(s.client, "record-nothing", main.dir)

	res, args = g.reproduce(s.client, "log-tracked", main.dir)
	r, _, script = replay(t, main.dir, step(args, res))
	tracked, err := r.Tracked(interopCtx(t), "a.txt")
	require.NoError(t, err)
	require.True(t, tracked)
	require.NoError(t, script.Done())

	writeFile(t, main.root, "c.txt", "charlie\n")
	res, args = g.reproduce(s.client, "log-untracked", main.dir)
	r, _, script = replay(t, main.dir, step(args, res))
	tracked, err = r.Tracked(interopCtx(t), "c.txt")
	require.NoError(t, err)
	require.False(t, tracked)
	require.NoError(t, script.Done())
	require.NoError(t, main.root.Remove("c.txt"))

	writeFile(t, main.root, "a.txt", "alpha, edited\n")
	g.reproduce(s.client, "record-identity-missing", main.dir)
	writeFile(t, main.root, "a.txt", "alpha\n")
	require.True(t, s.status(main).Clean)

	g.reproduce(s.client, "log-view-not-found", main.dir)
	g.reproduce(s.client, "view-switch-not-found", main.dir)

	require.NoError(t, main.repo.CreateView(interopCtx(t), "feature", "dev"))
	require.NoError(t, main.repo.SwitchView(interopCtx(t), "feature"))
	res, args = g.reproduce(s.client, "view-list", main.dir)
	r, _, script = replay(t, main.dir, step(args, res))
	views, err := r.Views(interopCtx(t))
	require.NoError(t, err)
	require.True(t, viewNamed(t, views, "feature").Current)
	require.NoError(t, script.Done())

	g.reproduce(s.client, "view-create-exists", main.dir)
	g.reproduce(s.client, "view-create-too-long", main.dir)
	g.reproduce(s.client, "view-create-invalid", main.dir)
	g.reproduce(s.client, "parse-unknown-arg", main.dir)

	writeFile(t, main.root, "a.txt", "alpha, edited\n")
	g.reproduce(s.client, "view-switch-unrecorded", main.dir)
	writeFile(t, main.root, "a.txt", "alpha\n")
	require.True(t, s.status(main).Clean)

	writeFile(t, s.tmp, "outside.txt", "outside\n")
	withoutCoreDumps(t, func() {
		g.reproduce(s.client, "add-panic", main.dir)
	})

	// A moved copy.
	moved := filepath.Join(s.dir, "work", "moved")
	require.NoError(t, os.CopyFS(moved, main.root.FS()))
	g.reproduce(s.client, "status-moved", moved)
	g.reproduce(s.client, "log-moved", moved)

	// A dirty working copy.
	dirty := s.initRepo("dirty")
	writeFile(t, dirty.root, "a.txt", "alpha\n")
	writeFile(t, dirty.root, "b.txt", "bravo\n")
	s.add(dirty, "a.txt", "b.txt")
	s.record(dirty, "golden", "base", "a.txt", "b.txt")
	writeFile(t, dirty.root, "a.txt", "alpha, edited\n")
	writeFile(t, dirty.root, "d.txt", "delta\n")
	s.add(dirty, "d.txt")
	writeFile(t, dirty.root, "u.txt", "untracked\n")
	require.NoError(t, dirty.root.Remove("b.txt"))
	res, args = g.reproduce(s.client, "status-dirty", dirty.dir)
	r, _, script = replay(t, dirty.dir, step(args, res))
	st, err = r.Status(interopCtx(t))
	require.NoError(t, err)
	codes := make([]string, 0, len(st.Entries))
	for _, e := range st.Entries {
		codes = append(codes, e.Code)
	}
	require.Subset(t, codes, []string{"M", "A", "?", "D"})
	require.NoError(t, script.Done())

	// A conflicted working copy: another view's change to the same line,
	// inserted into dev.
	conflict := s.initRepo("conflict")
	writeFile(t, conflict.root, "a.txt", "one\ntwo\n")
	s.add(conflict, "a.txt")
	s.record(conflict, "golden", "base", "a.txt")
	require.NoError(t, conflict.repo.CreateView(interopCtx(t), "other", "dev"))
	require.NoError(t, conflict.repo.SwitchView(interopCtx(t), "other"))
	writeFile(t, conflict.root, "a.txt", "one, from other\ntwo\n")
	other := s.record(conflict, "golden", "other", "a.txt")
	require.NoError(t, conflict.repo.SwitchView(interopCtx(t), "dev"))
	writeFile(t, conflict.root, "a.txt", "one, from dev\ntwo\n")
	s.record(conflict, "golden", "dev", "a.txt")
	s.run(conflict.dir, atomiccli.Command{Sub: []string{"insert", "change"}, Operands: []string{other.Hash}})
	res, args = g.reproduce(s.client, "status-conflicted", conflict.dir)
	r, _, script = replay(t, conflict.dir, step(args, res))
	st, err = r.Status(interopCtx(t))
	require.NoError(t, err)
	a1, ok := entryFor(st, "a.txt")
	require.True(t, ok, "a.txt has no status entry: %+v", st.Entries)
	require.Equal(t, "C", a1.Code)
	require.NoError(t, script.Done())
	g.reproduce(s.client, "record-conflict-markers", conflict.dir)

	// Remotes. remote add makes no connection.
	remotes := s.initRepo("remotes")
	res, args = g.reproduce(s.client, "remote-v-none", remotes.dir)
	r, _, script = replay(t, remotes.dir, step(args, res))
	list, err := r.Remotes(interopCtx(t))
	require.NoError(t, err)
	require.Empty(t, list)
	require.NoError(t, script.Done())
	g.reproduce(s.client, "push-no-origin", remotes.dir)
	s.remoteAdd(remotes, true, "origin", "https://tenant.atomic.storage/workspaces/w/projects/p/code")
	s.remoteAdd(remotes, false, "mirror", "https://bob:secret@Tenant.Atomic.Storage/workspaces/w/projects/p")
	res, args = g.reproduce(s.client, "remote-v", remotes.dir)
	r, _, script = replay(t, remotes.dir, step(args, res))
	list, err = r.Remotes(interopCtx(t))
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.NoError(t, script.Done())

	// A closed port, standing in for the one the capture picked.
	cloneArgs := g.idx.Samples["clone-closed-port"].Args
	capturedURL := cloneArgs[len(cloneArgs)-2]
	// The samples' own scheme and path, so that only the port differs from
	// the captured command; repo's calls take only https (interopClosedURL).
	closedURL := "http://127.0.0.1:1/workspaces/w/projects/p/code"
	s.remoteAdd(main, true, "origin", closedURL)
	g.reproduce(s.client, "push-closed-port", main.dir)
	g.reproduce(s.client, "push-bad-identity", main.dir)
	g.reproduce(s.client, "view-list-remote-closed-port", main.dir)
	clones, _ := s.mkdir("clones")
	_, args = g.reproduce(s.client, "clone-closed-port", clones, capturedURL, closedURL)
	target, err := filepath.Rel(s.dir, args[len(args)-1])
	require.NoError(t, err)
	require.True(t, filepath.IsLocal(target), "the clone target %s is outside the sandbox", args[len(args)-1])
	_, err = s.tmp.Lstat(target)
	require.ErrorIs(t, err, fs.ErrNotExist)
	g.reproduce(s.client, "clone-target-exists", filepath.Join(s.dir, "work"), capturedURL, closedURL)

	// Every captured sample is reproduced or skipped with a reason, never
	// both and never neither.
	for name := range g.idx.Samples {
		if strings.HasPrefix(name, syntheticPrefix) || strings.HasPrefix(name, "remote/") {
			continue
		}
		reason, skip := skipped[name]
		require.False(t, skip && g.done[name], "sample %s is both reproduced and skipped", name)
		require.True(t, skip || g.done[name], "sample %s is neither reproduced nor in the skip table", name)
		require.True(t, !skip || reason != "", "sample %s is skipped without a reason", name)
	}
	for name := range skipped {
		require.Contains(t, g.idx.Samples, name, "the skip table names %s, which is not a sample", name)
	}
}
