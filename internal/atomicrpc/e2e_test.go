//go:build e2e

// The end-to-end tests (docs/sidecar.md §9, SC13). They run against the real
// sidecar and a real repository, from another container, through
// compose.e2e.yaml:
//
//	docker compose -f compose.yaml -f compose.e2e.yaml up --build --abort-on-container-exit --exit-code-from e2e
//
// They run in the order they are written, on the one repository the init job
// made (deploy/atomic-cli/e2e-init.sh), and each one starts from what the one
// before it left. None of them is parallel.
//
// This file is the tests' edge: it is the only place that reads the
// environment, dials a real socket or writes a real file.

package atomicrpc_test

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicrpc"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// The environment the e2e service in compose.e2e.yaml sets.
const (
	socketVar  = "DOCEDIT_ATOMICD_SOCKET"
	workdirVar = "DOCEDIT_WORKDIR"
)

// originURL is the remote the init job adds: a closed port on the loopback
// address.
const originURL = "https://127.0.0.1:1/workspaces/w/projects/p"

// The views these tests create, and one that never exists.
const (
	featureView = "feature"
	noSuchView  = "nosuch"
)

// unixDialer is the tests' [atomicrpc.Dialer]: a real Unix socket, through
// a net.Dialer.
type unixDialer struct {
	dialer net.Dialer
}

func (d *unixDialer) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	return d.dialer.DialContext(ctx, "unix", path)
}

// e2eEnv is one test's view of the stack: a client on its own connection to
// the sidecar, the working copy's path, and a root to write files in it.
type e2eEnv struct {
	conn    *grpc.ClientConn
	client  *atomicrpc.Client
	workdir string
	files   *os.Root
}

// requireEnv returns the environment variable name, and fails the test when
// it is unset or empty.
func requireEnv(t *testing.T, name string) string {
	t.Helper()
	v, ok := os.LookupEnv(name)
	require.Truef(t, ok, "%s is not set; run the tests through compose.e2e.yaml", name)
	require.NotEmptyf(t, v, "%s is empty; run the tests through compose.e2e.yaml", name)
	return v
}

// newE2EEnv reads the environment and connects to the sidecar. It makes no
// call: gRPC connects on the first one.
func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	socket := requireEnv(t, socketVar)
	workdir := requireEnv(t, workdirVar)

	conn, err := atomicrpc.Dial(&unixDialer{}, socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// Request IDs must not repeat across tests, so they come from the
	// operating system's random source rather than a seeded one.
	client, err := atomicrpc.New(conn, rand.Reader)
	require.NoError(t, err)

	files, err := os.OpenRoot(workdir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = files.Close() })

	return &e2eEnv{conn: conn, client: client, workdir: workdir, files: files}
}

// resolve resolves the working copy.
func (e *e2eEnv) resolve(t *testing.T) *atomicrpc.Repo {
	t.Helper()
	r, err := e.client.Resolve(t.Context(), e.workdir)
	require.NoError(t, err)
	return r
}

// write replaces the file at name, relative to the working copy, with data.
func (e *e2eEnv) write(t *testing.T, name, data string) {
	t.Helper()
	require.NoError(t, e.files.WriteFile(name, []byte(data), 0o644))
}

// read returns the file at name, relative to the working copy.
func (e *e2eEnv) read(t *testing.T, name string) string {
	t.Helper()
	b, err := e.files.ReadFile(name)
	require.NoError(t, err)
	return string(b)
}

// entry is the part of a [repo.StatusEntry] these tests compare.
type entry struct {
	Path, Status, Code string
}

// entries returns the working copy's status entries.
func entries(t *testing.T, r *atomicrpc.Repo) []entry {
	t.Helper()
	st, err := r.Status(t.Context())
	require.NoError(t, err)
	out := make([]entry, 0, len(st.Entries))
	for _, e := range st.Entries {
		out = append(out, entry{Path: e.Path, Status: e.Status, Code: e.Code})
	}
	return out
}

// requireKind requires err to be a [*repo.Error] of the given kind.
func requireKind(t *testing.T, err error, kind repo.Kind) {
	t.Helper()
	require.Error(t, err)
	var re *repo.Error
	require.Truef(t, errors.As(err, &re), "%v is a %T, not a *repo.Error", err, err)
	require.Equalf(t, kind, re.Kind, "%v: code %q, message %q, cause %v", re, re.Code, re.Message, re.Err)
}

func TestE2E_Version(t *testing.T) {
	e := newE2EEnv(t)
	v, err := e.client.Version(t.Context())
	require.NoError(t, err)
	require.Equal(t, "0.22.1", v.Implementation)
	require.Equal(t, uint32(2), v.Protocol)
}

// TestE2E_AcrossContainers checks §3.4's caller check across containers: the
// sidecar runs in the atomicd container and this test in the e2e one, as the
// same DOCEDIT_UID, and the first call on a fresh connection, Health and then
// Resolve, which also needs the contract version, succeeds.
func TestE2E_AcrossContainers(t *testing.T) {
	e := newE2EEnv(t)
	_, err := atomicpb.NewDaemonServiceClient(e.conn).Health(t.Context(), &atomicpb.HealthRequest{})
	require.NoError(t, err)
	_, err = e.client.Resolve(t.Context(), e.workdir)
	require.NoError(t, err)
}

func TestE2E_Resolve(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	require.Equal(t, e.workdir, r.Root())
	require.NotEmpty(t, r.CurrentView())
}

func TestE2E_StatusMapping(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	require.Empty(t, entries(t, r), "the init job left the working copy dirty")

	e.write(t, "seed.txt", "seed, modified\n")
	e.write(t, "new.txt", "new\n")
	require.NoError(t, e.files.Remove("gone.txt"))

	require.Equal(t, []entry{
		{Path: "gone.txt", Status: "deleted", Code: "D"},
		{Path: "new.txt", Status: "untracked", Code: "?"},
		{Path: "seed.txt", Status: "modified", Code: "M"},
	}, entries(t, r))
}

// TestE2E_Tracked checks R6: the tracked check by Status against a tracked, a
// deleted, an untracked and an ignored file.
func TestE2E_Tracked(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	for _, tc := range []struct {
		path    string
		tracked bool
	}{
		{path: "seed.txt", tracked: true},
		{path: "gone.txt", tracked: true},
		{path: "new.txt", tracked: false},
		{path: "ignored.txt", tracked: false},
	} {
		got, err := r.Tracked(t.Context(), tc.path)
		require.NoError(t, err, tc.path)
		require.Equal(t, tc.tracked, got, tc.path)
	}
}

func TestE2E_RecordAndSignature(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	st, err := r.Status(t.Context())
	require.NoError(t, err)

	ch, err := r.Record(t.Context(), repo.RecordRequest{
		Message:  "e2e: record seed.txt",
		Paths:    []string{"seed.txt"},
		Expected: st.State,
	})
	require.NoError(t, err)
	require.Len(t, ch.Hash, 52)
	require.Equal(t, "e2e: record seed.txt", ch.Message)
	require.NotEmpty(t, ch.Authors)
	for _, a := range ch.Authors {
		require.Equal(t, "e2e", a.Name)
	}

	// GetChange isn't one of the client's calls, so it is made on the
	// generated client, with the contract version the sidecar requires.
	hash, err := base32Hash(ch.Hash)
	require.NoError(t, err)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-atomic-contract-version", "2")
	resolved, err := atomicpb.NewDaemonServiceClient(e.conn).ResolveRepository(ctx, &atomicpb.ResolveRepositoryRequest{Path: e.workdir})
	require.NoError(t, err)
	got, err := atomicpb.NewRepositoryQueryServiceClient(e.conn).GetChange(ctx, &atomicpb.GetChangeRequest{
		Repository: resolved.GetRepository(),
		Ref:        &atomicpb.ChangeRef{Kind: &atomicpb.ChangeRef_Hash{Hash: hash}},
		Includes:   &atomicpb.ChangeIncludes{Metadata: true, Signatures: true},
	})
	require.NoError(t, err)
	// libatomic leaves signatures empty, even when asked for them (W16), so
	// has_signature is what shows the signature.
	require.True(t, got.GetChange().GetHasSignature())

	for _, en := range entries(t, r) {
		require.NotEqual(t, "seed.txt", en.Path)
	}
}

// TestE2E_Fence checks SD15's fence: a record whose expected state is from
// before another record is refused as Stale, and records nothing.
func TestE2E_Fence(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	st, err := r.Status(t.Context())
	require.NoError(t, err)
	before := st.State

	e.write(t, "seed.txt", "seed, fenced\n")
	_, err = r.Record(t.Context(), repo.RecordRequest{Message: "e2e: fence", Paths: []string{"seed.txt"}, Expected: before})
	require.NoError(t, err)

	e.write(t, "seed.txt", "seed, stale\n")
	_, err = r.Record(t.Context(), repo.RecordRequest{Message: "e2e: stale", Paths: []string{"seed.txt"}, Expected: before})
	requireKind(t, err, repo.Stale)
	require.Contains(t, entries(t, r), entry{Path: "seed.txt", Status: "modified", Code: "M"})

	// Back to what was recorded, for the tests that follow.
	e.write(t, "seed.txt", "seed, fenced\n")
	for _, en := range entries(t, r) {
		require.NotEqual(t, "seed.txt", en.Path)
	}
}

func TestE2E_NothingToRecord(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	_, err := r.Record(t.Context(), repo.RecordRequest{Message: "e2e: nothing", Paths: []string{"seed.txt"}})
	requireKind(t, err, repo.NothingToRecord)
}

func TestE2E_Views(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	current := r.CurrentView()

	// The sidecar refuses to switch away from a deleted tracked file, as from
	// any unrecorded change, but not from an untracked one. So gone.txt's
	// deletion is recorded first, and new.txt stays untracked through the
	// switch.
	_, err := r.Record(t.Context(), repo.RecordRequest{Message: "e2e: remove gone.txt", Paths: []string{"gone.txt"}})
	require.NoError(t, err)
	require.Equal(t, []entry{{Path: "new.txt", Status: "untracked", Code: "?"}}, entries(t, r))

	require.NoError(t, r.CreateView(t.Context(), featureView, current))
	l, err := r.Views(t.Context())
	require.NoError(t, err)
	feature := findView(t, l, featureView)
	require.Equal(t, "draft", feature.Scope)
	require.NotNil(t, feature.Parent)
	require.Equal(t, current, *feature.Parent)
	require.False(t, feature.Current)
	require.NotNil(t, l.CurrentView)
	require.Equal(t, current, *l.CurrentView)

	require.NoError(t, r.SwitchView(t.Context(), featureView))
	st, err := r.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, featureView, st.View)

	requireKind(t, r.CreateView(t.Context(), featureView, current), repo.ViewExists)
	requireKind(t, r.SwitchView(t.Context(), noSuchView), repo.ViewNotFound)
}

// TestE2E_DirtySwitch checks that the sidecar refuses to switch away from
// unrecorded changes. The editor records only tracked files (design.md D2),
// so new.txt is never recorded.
func TestE2E_DirtySwitch(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	require.Equal(t, featureView, r.CurrentView())
	l, err := r.Views(t.Context())
	require.NoError(t, err)
	first := findView(t, l, featureView).Parent
	require.NotNil(t, first)

	e.write(t, "seed.txt", "seed, dirty on feature\n")
	requireKind(t, r.SwitchView(t.Context(), *first), repo.UnrecordedChanges)

	st, err := r.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, featureView, st.View)
	require.Equal(t, "seed, dirty on feature\n", e.read(t, "seed.txt"))
}

func TestE2E_Remotes(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	// The parser Remotes itself uses.
	want, err := repo.ParseRemoteURL(originURL)
	require.NoError(t, err)

	remotes, err := r.Remotes(t.Context())
	require.NoError(t, err)
	var origin *repo.Remote
	for i := range remotes {
		if remotes[i].Name == "origin" {
			origin = &remotes[i]
		}
	}
	require.NotNil(t, origin, "no remote named origin in %v", remotes)
	require.Truef(t, want.Equal(origin.URL), "origin's URL is %v, not %v", origin.URL, want)
}

func TestE2E_PushOffline(t *testing.T) {
	e := newE2EEnv(t)
	r := e.resolve(t)
	_, err := r.Push(t.Context(), repo.PushRequest{
		Remote:         "origin",
		View:           r.CurrentView(),
		RequestTimeout: 30 * time.Second,
	})
	requireKind(t, err, repo.Offline)
}

// findView returns the view called name in l, and fails the test when there
// is none.
func findView(t *testing.T, l repo.ViewList, name string) repo.View {
	t.Helper()
	for _, v := range l.Views {
		if v.Name == name {
			return v
		}
	}
	require.FailNowf(t, "no such view", "%q is not among %v", name, l.Views)
	return repo.View{}
}

// base32Hash decodes a change hash as [atomicrpc.Repo.Record] renders it.
func base32Hash(s string) (*atomicpb.Hash, error) {
	b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	if err != nil {
		return nil, err
	}
	return &atomicpb.Hash{Value: b, Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3}, nil
}
