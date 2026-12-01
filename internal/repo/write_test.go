package repo_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli/atomicclitest"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// goldenMessage is the message the record sample was captured with. Its
// second line is shaped like a record header.
const goldenMessage = "golden sample\n[dev 1/AAAAAAAAAAAA] not a header"

// goldenHash is the hash the change sample prints, and goldenPrefix the
// prefix the record sample's header names.
const (
	goldenHash   = "5CG7BQZXBGXB4ZWWB4F7HCSXMNQP2HYJ7X6VUIJJ3W4SJ2EDNYLA"
	goldenPrefix = "5CG7BQZXBGXB"
)

func recordArgv(identity, message string, paths ...string) []string {
	argv := []string{"--no-color", "record", "--identity=" + identity, "--message=" + message, "--"}
	return append(argv, paths...)
}

func changeArgv(prefix string) []string {
	return []string{"--no-color", "change", "--format=json", "--", prefix}
}

func viewCreateArgv(name, from string) []string {
	return []string{"--no-color", "view", "create", "--from=" + from, "--", name}
}

func viewSwitchArgv(name string) []string {
	return []string{"--no-color", "view", "switch", "--", name}
}

// requireCalls checks that script used every step and ran exactly argvs, in
// order, in testDir.
func requireCalls(t *testing.T, script *atomicclitest.Script, argvs ...[]string) {
	t.Helper()
	require.NoError(t, script.Done())
	calls := script.Calls()
	require.Len(t, calls, len(argvs))
	for i, c := range calls {
		require.Equal(t, testBin, c.Path)
		require.Equal(t, testDir, c.Dir)
		require.Equal(t, argvs[i], c.Args)
	}
}

// hashLike matches a change hash or a prefix of one.
var hashLike = regexp.MustCompile(`[A-Z2-7]{8,}`)

// requireNoQuote checks that err's text quotes no part of stdout: no line of
// it, no string value of a JSON document, and no hash or hash prefix. Unlike
// requireNoOutput it does not compare single words, so the fixed reason may
// use words such as "header" that a sample also prints.
func requireNoQuote(t *testing.T, err error, stdout []byte) {
	t.Helper()
	text := err.Error()
	var quotes []string
	var v any
	if json.Unmarshal(stdout, &v) == nil {
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case map[string]any:
				for _, e := range v {
					walk(e)
				}
			case []any:
				for _, e := range v {
					walk(e)
				}
			case string:
				quotes = append(quotes, v)
			}
		}
		walk(v)
	}
	for _, line := range strings.Split(string(stdout), "\n") {
		quotes = append(quotes, strings.TrimSpace(line))
	}
	quotes = append(quotes, hashLike.FindAllString(string(stdout), -1)...)
	for _, q := range quotes {
		if len(q) < 3 {
			continue
		}
		require.NotContains(t, text, q, "the error quotes atomic's output")
	}
}

func TestChangeDoc(t *testing.T) {
	t.Parallel()

	t.Run("has exactly four fields and their tags", func(t *testing.T) {
		t.Parallel()
		typ := reflect.TypeFor[repo.ChangeDoc]()
		want := []struct{ name, tag string }{
			{"Hash", "hash"},
			{"Message", "message"},
			{"Authors", "authors"},
			{"Timestamp", "timestamp"},
		}
		require.Equal(t, len(want), typ.NumField())
		for i, w := range want {
			f := typ.Field(i)
			require.Equal(t, w.name, f.Name)
			require.Equal(t, w.tag, f.Tag.Get("json"))
		}
		require.Equal(t, reflect.TypeFor[[]repo.Author](), typ.Field(2).Type)
	})

	t.Run("the captured document has no trailing newline and unknown keys", func(t *testing.T) {
		t.Parallel()
		doc := string(golden(t, "change").Stdout)
		require.False(t, strings.HasSuffix(doc, "\n"))
		for _, k := range []string{`"dependencies"`, `"hunks"`, `"has_provenance"`} {
			require.Contains(t, doc, k)
		}
	})
}

func TestRepo_Record(t *testing.T) {
	t.Parallel()

	t.Run("records the captured sample", func(t *testing.T) {
		t.Parallel()
		argv := recordArgv("golden", goldenMessage, "a.txt", "b.txt")
		r, script := newRepo(t,
			sampleStep(t, "record", argv),
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		got, err := r.Record(context.Background(), repo.RecordRequest{
			Identity: "golden",
			Message:  goldenMessage,
			Paths:    []string{"a.txt", "b.txt"},
		})
		require.NoError(t, err)
		require.Equal(t, repo.Change{
			Hash:    goldenHash,
			Message: goldenMessage,
			Authors: []repo.Author{{Name: "golden", Email: "golden@example.invalid"}},
		}, got)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))

		calls := script.Calls()
		require.Equal(t, "--no-color", calls[0].Args[0])
		require.Equal(t, "--no-color", calls[1].Args[0])
		require.Contains(t, calls[0].Args, "--identity=golden")
		require.Equal(t, []string{"a.txt", "b.txt"}, operands(calls[0].Args))
		require.Equal(t, []string{goldenPrefix}, operands(calls[1].Args))
	})

	t.Run("keeps three paths in order and the identity name unchanged", func(t *testing.T) {
		t.Parallel()
		paths := []string{"z.md", "a.md", "docs/m.md"}
		argv := recordArgv("work laptop", "three files", paths...)
		r, script := newRepo(t,
			atomicclitest.Step{Args: argv, Result: golden(t, "record")},
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		_, err := r.Record(context.Background(), repo.RecordRequest{
			Identity: "work laptop",
			Message:  "three files",
			Paths:    slices.Clone(paths),
		})
		require.NoError(t, err)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
		require.Equal(t, paths, operands(script.Calls()[0].Args))
	})

	t.Run("passes a multi-line message unchanged", func(t *testing.T) {
		t.Parallel()
		msg := "title\n\n  body line\n[x 1/AAAAAAAAAAAA] y\n"
		argv := recordArgv("golden", msg, "a.txt")
		r, script := newRepo(t,
			atomicclitest.Step{Args: argv, Result: golden(t, "record")},
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		_, err := r.Record(context.Background(), repo.RecordRequest{Identity: "golden", Message: msg, Paths: []string{"a.txt"}})
		require.NoError(t, err)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
		require.Contains(t, script.Calls()[0].Args, "--message="+msg)
	})

	t.Run("takes the prefix from line 1 only", func(t *testing.T) {
		t.Parallel()
		// The captured stdout repeats the message, whose second line is
		// shaped like a header with another prefix.
		stdout := string(golden(t, "record").Stdout)
		lines := strings.Split(stdout, "\n")
		require.True(t, strings.HasPrefix(lines[1], "[dev 1/AAAAAAAAAAAA] "))

		argv := recordArgv("golden", "m", "a.txt")
		r, script := newRepo(t,
			stdoutStep(argv, stdout),
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		got, err := r.Record(context.Background(), repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{"a.txt"}})
		require.NoError(t, err)
		require.Equal(t, goldenHash, got.Hash)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
	})

	t.Run("ignores the fence", func(t *testing.T) {
		t.Parallel()
		argv := recordArgv("golden", "m", "a.txt")
		r, script := newRepo(t,
			atomicclitest.Step{Args: argv, Result: golden(t, "record")},
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		_, err := r.Record(context.Background(), repo.RecordRequest{
			Identity: "golden",
			Message:  "m",
			Paths:    []string{"a.txt"},
			Expected: "NOT BASE32 AT ALL",
		})
		require.NoError(t, err)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
	})

	t.Run("an empty identity leaves out --identity, so atomic signs with its default", func(t *testing.T) {
		t.Parallel()
		argv := []string{"--no-color", "record", "--message=" + goldenMessage, "--", "a.txt", "b.txt"}
		r, script := newRepo(t,
			// The sample's output, which doesn't depend on the identity flag.
			atomicclitest.Step{Args: argv, Result: golden(t, "record")},
			sampleStep(t, "change", changeArgv(goldenPrefix)),
		)
		got, err := r.Record(context.Background(), repo.RecordRequest{Message: goldenMessage, Paths: []string{"a.txt", "b.txt"}})
		require.NoError(t, err)
		require.Equal(t, goldenHash, got.Hash)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
		for _, arg := range script.Calls()[0].Args {
			require.NotContains(t, arg, "--identity")
		}
	})

	t.Run("refuses an incomplete request without running atomic", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			req  repo.RecordRequest
		}{
			{"nil paths", repo.RecordRequest{Identity: "golden", Message: "m"}},
			{"empty paths", repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{}}},
			{"an empty path", repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{""}}},
			{"an empty path among others", repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{"a.txt", "", "b.txt"}}},
			{"empty message", repo.RecordRequest{Identity: "golden", Paths: []string{"a.txt"}}},
			{"blank message", repo.RecordRequest{Identity: "golden", Message: " \t\n\r\n ", Paths: []string{"a.txt"}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r, script := newRepo(t)
				_, err := r.Record(context.Background(), tc.req)
				require.Error(t, err)
				require.NoError(t, script.Done())
				require.Empty(t, script.Calls())
				for _, p := range tc.req.Paths {
					if p != "" {
						require.NotContains(t, err.Error(), p)
					}
				}
				if tc.req.Identity != "" {
					require.NotContains(t, err.Error(), tc.req.Identity)
				}
			})
		}
	})
}

// TestRepo_Record_schemaGuards checks that a record whose output is not a
// header followed by a matching change document is ErrSchema, with an error
// that repeats none of the output.
func TestRepo_Record_schemaGuards(t *testing.T) {
	t.Parallel()
	recordOut := string(golden(t, "record").Stdout)
	changeDoc := golden(t, "change").Stdout
	withHash := func(h any) []byte {
		return edit(t, changeDoc, func(v map[string]any) { v["hash"] = h })
	}

	headerCases := []struct{ name, stdout string }{
		{"empty stdout", ""},
		{"a blank line 1", "\n" + recordOut},
		{"line 1 not a header", "Recorded change\n" + recordOut},
		{"a lower-case prefix", "[dev 1/5cg7bqzxbgxb] golden sample\n"},
		{"a prefix too short", "[dev 1/5CG7BQZ] golden sample\n"},
		{"no space after the bracket", "[dev 1/5CG7BQZXBGXB]golden sample\n"},
		{"no view", "[ 1/5CG7BQZXBGXB] golden sample\n"},
		{"a header on line 2 only", "golden sample\n[dev 1/AAAAAAAAAAAA] not a header\n"},
	}
	for _, tc := range headerCases {
		t.Run("record/"+tc.name, func(t *testing.T) {
			t.Parallel()
			argv := recordArgv("golden", "m", "a.txt")
			r, script := newRepo(t, stdoutStep(argv, tc.stdout))
			_, err := r.Record(context.Background(), repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{"a.txt"}})
			require.ErrorIs(t, err, repo.ErrSchema)
			require.Contains(t, err.Error(), "record")
			requireCalls(t, script, argv)
			requireNoQuote(t, err, []byte(tc.stdout))
		})
	}

	changeCases := []struct {
		name   string
		stdout []byte
	}{
		{"without hash", edit(t, changeDoc, func(v map[string]any) { delete(v, "hash") })},
		{"hash null", withHash(nil)},
		{"hash empty", withHash("")},
		{"hash 51 characters", withHash(goldenHash[:51])},
		{"hash 53 characters", withHash(goldenHash + "A")},
		{"hash in lower case", withHash(strings.ToLower(goldenHash))},
		{"hash outside base32", withHash(goldenHash[:51] + "1")},
		{"hash a number", withHash(42)},
		{"hash with another prefix", withHash("AAAAAAAAAAAA" + goldenHash[12:])},
		{"not JSON", []byte("<html>oops</html>")},
		{"an array", []byte("[]")},
		{"empty", nil},
	}
	for _, tc := range changeCases {
		t.Run("change/"+tc.name, func(t *testing.T) {
			t.Parallel()
			argv := recordArgv("golden", "m", "a.txt")
			r, script := newRepo(t,
				atomicclitest.Step{Args: argv, Result: golden(t, "record")},
				stdoutStep(changeArgv(goldenPrefix), string(tc.stdout)),
			)
			_, err := r.Record(context.Background(), repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{"a.txt"}})
			require.ErrorIs(t, err, repo.ErrSchema)
			require.Contains(t, err.Error(), "change")
			require.NotContains(t, err.Error(), goldenPrefix)
			requireCalls(t, script, argv, changeArgv(goldenPrefix))
			requireNoQuote(t, err, tc.stdout)
		})
	}
}

func TestRepo_CreateView(t *testing.T) {
	t.Parallel()

	t.Run("runs exactly view create and never switches", func(t *testing.T) {
		t.Parallel()
		argv := viewCreateArgv("feature", "dev")
		r, script := newRepo(t, stdoutStep(argv, ""))
		require.NoError(t, r.CreateView(context.Background(), "feature", "dev"))
		requireCalls(t, script, argv)
		args := script.Calls()[0].Args
		require.Equal(t, "--no-color", args[0])
		require.Equal(t, []string{"feature"}, operands(args))
		require.NotContains(t, args, "--switch")
	})

	t.Run("refuses an invalid name without running atomic", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"", "a/b", "..", "a..b", "x.", "-x", strings.Repeat("a", 101), "stash/1", "a b"} {
			r, script := newRepo(t)
			err := r.CreateView(context.Background(), name, "dev")
			require.ErrorIs(t, err, repo.ErrInvalidViewName, "name %q", name)
			require.NoError(t, script.Done())
			require.Empty(t, script.Calls(), "name %q", name)
			if len(name) >= 3 {
				require.NotContains(t, err.Error(), name)
			}
		}
	})

	t.Run("refuses an empty from without running atomic", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t)
		err := r.CreateView(context.Background(), "feature", "")
		require.Error(t, err)
		require.NotErrorIs(t, err, repo.ErrInvalidViewName)
		require.NoError(t, script.Done())
		require.Empty(t, script.Calls())
	})
}

func TestRepo_SwitchView(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"dev", "stash/1", "a b", "-x", ".."} {
		t.Run("passes "+name+" unchanged", func(t *testing.T) {
			t.Parallel()
			argv := viewSwitchArgv(name)
			r, script := newRepo(t, stdoutStep(argv, ""))
			require.NoError(t, r.SwitchView(context.Background(), name))
			requireCalls(t, script, argv)
			args := script.Calls()[0].Args
			require.Equal(t, "--no-color", args[0])
			require.Equal(t, []string{name}, operands(args))
			require.NotContains(t, args, "--force")
			require.NotContains(t, args, "--stash")
		})
	}

	t.Run("refuses an empty name without running atomic", func(t *testing.T) {
		t.Parallel()
		r, script := newRepo(t)
		require.Error(t, r.SwitchView(context.Background(), ""))
		require.NoError(t, script.Done())
		require.Empty(t, script.Calls())
	})
}

// TestRepo_mutationFailures checks that every failed mutation comes back as
// the classified *Error with the command's Op.
func TestRepo_mutationFailures(t *testing.T) {
	t.Parallel()
	record := func(identity string) func(*repo.Repo) error {
		return func(r *repo.Repo) error {
			_, err := r.Record(context.Background(), repo.RecordRequest{Identity: identity, Message: "x", Paths: []string{"a.txt"}})
			return err
		}
	}

	kinds := []struct {
		sample string
		argv   []string
		call   func(*repo.Repo) error
		op     string
		kind   repo.Kind
	}{
		{"record-nothing", recordArgv("golden", "x", "a.txt"), record("golden"), "record", repo.NothingToRecord},
		{"record-conflict-markers", recordArgv("golden", "x", "a.txt"), record("golden"), "record", repo.ConflictMarkers},
		{"record-identity-missing", recordArgv("nosuch", "x", "a.txt"), record("nosuch"), "record", repo.IdentityMissing},
		{"view-switch-unrecorded", viewSwitchArgv("dev"), func(r *repo.Repo) error {
			return r.SwitchView(context.Background(), "dev")
		}, "view switch", repo.UnrecordedChanges},
		{"view-create-exists", viewCreateArgv("feature", "dev"), func(r *repo.Repo) error {
			return r.CreateView(context.Background(), "feature", "dev")
		}, "view create", repo.ViewExists},
		{"view-switch-not-found", viewSwitchArgv("nosuch"), func(r *repo.Repo) error {
			return r.SwitchView(context.Background(), "nosuch")
		}, "view switch", repo.ViewNotFound},
	}
	for _, tc := range kinds {
		t.Run(tc.sample, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, sampleStep(t, tc.sample, tc.argv))
			err := tc.call(r)
			requireCalls(t, script, tc.argv)
			var e *repo.Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.op, e.Op)
			require.Equal(t, tc.kind, e.Kind)
			require.Equal(t, golden(t, tc.sample).ExitCode, e.Exit)
			var exitErr *atomiccli.ExitError
			require.ErrorAs(t, err, &exitErr)
		})
	}

	t.Run("a failed change lookup", func(t *testing.T) {
		t.Parallel()
		argv := recordArgv("golden", "x", "a.txt")
		r, script := newRepo(t,
			atomicclitest.Step{Args: argv, Result: golden(t, "record")},
			atomicclitest.Step{Args: changeArgv(goldenPrefix), Result: golden(t, "log-locked")},
		)
		err := record("golden")(r)
		requireCalls(t, script, argv, changeArgv(goldenPrefix))
		var e *repo.Error
		require.ErrorAs(t, err, &e)
		require.Equal(t, "change", e.Op)
		require.Equal(t, repo.Locked, e.Kind)
	})

	runErr := errors.New("runner broke")
	ops := []struct {
		op    string
		steps []atomicclitest.Step
		call  func(*repo.Repo) error
	}{
		{"record", []atomicclitest.Step{{Args: recordArgv("golden", "x", "a.txt"), Err: runErr}}, record("golden")},
		{"change", []atomicclitest.Step{
			{Args: recordArgv("golden", "x", "a.txt"), Result: golden(t, "record")},
			{Args: changeArgv(goldenPrefix), Err: runErr},
		}, record("golden")},
		{"view create", []atomicclitest.Step{{Args: viewCreateArgv("feature", "dev"), Err: runErr}}, func(r *repo.Repo) error {
			return r.CreateView(context.Background(), "feature", "dev")
		}},
		{"view switch", []atomicclitest.Step{{Args: viewSwitchArgv("dev"), Err: runErr}}, func(r *repo.Repo) error {
			return r.SwitchView(context.Background(), "dev")
		}},
	}
	for _, tc := range ops {
		t.Run("runner error: "+tc.op, func(t *testing.T) {
			t.Parallel()
			r, script := newRepo(t, tc.steps...)
			err := tc.call(r)
			require.NoError(t, script.Done())
			require.Len(t, script.Calls(), len(tc.steps))
			var e *repo.Error
			require.ErrorAs(t, err, &e)
			require.Equal(t, tc.op, e.Op)
			require.Equal(t, repo.Internal, e.Kind)
			require.ErrorIs(t, err, runErr)
		})
	}
}

// TestRepo_Record_redaction checks design §8.2: a failed record's error text
// holds none of the message, the paths, the identity name or atomic's stderr.
func TestRepo_Record_redaction(t *testing.T) {
	t.Parallel()
	req := repo.RecordRequest{
		Identity: "golden",
		Message:  "Quarterly forecast: confidential draft",
		Paths:    []string{"a.txt", "reports/q3-forecast.md"},
	}
	res := golden(t, "record-conflict-markers")
	require.Contains(t, string(res.Stderr), "a.txt", "the sample no longer names the file")

	argv := recordArgv(req.Identity, req.Message, req.Paths...)
	r, script := newRepo(t, atomicclitest.Step{Args: argv, Result: res})
	_, err := r.Record(context.Background(), req)
	requireCalls(t, script, argv)

	var e *repo.Error
	require.ErrorAs(t, err, &e)
	require.Equal(t, repo.ConflictMarkers, e.Kind)
	text := err.Error()
	require.NotContains(t, text, req.Message)
	for _, w := range strings.Fields(req.Message) {
		if len(w) >= 3 {
			require.NotContains(t, text, w)
		}
	}
	for _, p := range req.Paths {
		require.NotContains(t, text, p)
	}
	require.NotContains(t, text, req.Identity)
	require.NotContains(t, text, e.Message)
}

// TestRepo_Record_serialised checks that a record's two commands, run beside
// other calls, never overlap any command in the runner, and that Record does
// not take the mutex while it holds it, which would deadlock.
func TestRepo_Record_serialised(t *testing.T) {
	t.Parallel()
	recordRes := golden(t, "record")
	changeRes := golden(t, "change")
	recArgv := recordArgv("golden", "m", "a.txt")

	var inFlight, peak, calls atomic.Int32
	runner := atomiccli.RunnerFunc(func(_ context.Context, c atomiccli.Cmd) (atomiccli.Result, error) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		for range 50 {
			runtime.Gosched()
		}
		calls.Add(1)
		inFlight.Add(-1)
		switch {
		case slices.Equal(c.Args, recArgv):
			return recordRes, nil
		case slices.Equal(c.Args, changeArgv(goldenPrefix)):
			return changeRes, nil
		case slices.Equal(c.Args, viewSwitchArgv("dev")):
			return atomiccli.Result{}, nil
		}
		return atomiccli.Result{}, errors.New("unexpected argv")
	})
	c, err := atomiccli.NewClient(runner, testBin, []string{"HOME=" + testHome})
	require.NoError(t, err)
	r, err := repo.Open(c, testDir)
	require.NoError(t, err)

	const goroutines, rounds = 8, 10
	errs := make(chan error, goroutines*rounds*2)
	for range goroutines {
		go func() {
			for range rounds {
				_, err := r.Record(context.Background(), repo.RecordRequest{Identity: "golden", Message: "m", Paths: []string{"a.txt"}})
				errs <- err
				errs <- r.SwitchView(context.Background(), "dev")
			}
		}()
	}
	for range goroutines * rounds * 2 {
		require.NoError(t, <-errs)
	}
	require.Equal(t, int32(goroutines*rounds*3), calls.Load())
	require.Equal(t, int32(1), peak.Load())
}
