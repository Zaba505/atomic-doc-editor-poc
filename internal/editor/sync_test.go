package editor_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

func TestOpenContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var errAfterCancel error
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}},
			onStatus: func(sctx context.Context, _ int) {
				cancel()
				errAfterCancel = sctx.Err()
			},
		}
		f := &fakeFiles{reads: map[string]readResult{name: {doc: document(t, p, "x\n")}}}
		c := config(r, f)
		s := newService(t, c)

		_, err := s.Open(ctx, p)
		require.NoError(t, err)

		calls := r.Calls()
		require.Len(t, calls, 1)
		require.True(t, calls[0].HasDeadline)
		require.Equal(t, start.Add(c.CLITimeout), calls[0].Deadline)
		require.ErrorIs(t, errAfterCancel, context.Canceled, "Status's context derives from the request's")
	})
}

func TestTrackedContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		start := time.Now()
		r := &fakeRepo{statuses: []statusResult{{st: status("dev")}}, tracked: map[string]bool{name: true}}
		f := &fakeFiles{reads: map[string]readResult{name: {doc: document(t, p, "x\n")}}}
		c := config(r, f)
		s := newService(t, c)

		_, err := s.Open(t.Context(), p)
		require.NoError(t, err)

		calls := r.Calls()
		require.Equal(t, []string{"Status", "Tracked"}, r.Ops())
		for _, call := range calls {
			require.True(t, call.HasDeadline, call.Op)
			require.Equal(t, start.Add(c.CLITimeout), call.Deadline, call.Op)
			require.NoError(t, call.Err, call.Op)
		}
		require.Equal(t, name, calls[1].Arg)
	})
}

func TestSaveContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		r := &fakeRepo{statuses: []statusResult{
			{st: status("dev", entry(name, "modified", "M"))},
			{st: status("dev", entry(name, "modified", "M"))},
		}}
		written := document(t, p, "mine\n")
		f := &fakeFiles{write: func(workspace.Path, string, string) (workspace.Document, error) {
			cancel()
			return written, nil
		}}
		c := config(r, f)
		lifetime, stop := context.WithCancel(context.Background())
		defer stop()
		c.Lifetime = lifetime
		s := newService(t, c)

		got, err := s.Save(ctx, editor.SaveRequest{Path: p, View: "dev", Base: "b", Text: "mine\n"})
		require.NoError(t, err)
		require.Equal(t, written, got.Doc)
		require.Equal(t, editor.FileUnrecorded, got.State)

		require.ErrorIs(t, ctx.Err(), context.Canceled)
		calls := r.Calls()
		require.Equal(t, []string{"Status", "Status"}, r.Ops())
		for _, call := range calls {
			require.NoError(t, call.Err, "Save's Status calls run under the lifetime, not the request")
			require.True(t, call.HasDeadline)
			require.Equal(t, start.Add(c.CLITimeout), call.Deadline)
		}
	})
}

func TestSaveLifetimeDerived(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		r := &fakeRepo{statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}}}
		written := document(t, p, "mine\n")
		f := &fakeFiles{write: func(workspace.Path, string, string) (workspace.Document, error) {
			return written, nil
		}}
		c := config(r, f)
		lifetime, stop := context.WithCancel(context.Background())
		stop() // shutdown has begun
		c.Lifetime = lifetime
		s := newService(t, c)

		_, err := s.Save(t.Context(), editor.SaveRequest{Path: p, View: "dev"})
		require.NoError(t, err)
		calls := r.Calls()
		require.NotEmpty(t, calls)
		require.ErrorIs(t, calls[0].Err, context.Canceled, "Save's Status call derives from the lifetime")
	})
}

func TestBusy(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	seconds := map[string]func(s *editor.Service, p workspace.Path) error{
		"Open": func(s *editor.Service, p workspace.Path) error {
			_, err := s.Open(context.Background(), p)
			return err
		},
		"Save": func(s *editor.Service, p workspace.Path) error {
			_, err := s.Save(context.Background(), editor.SaveRequest{Path: p, View: "dev"})
			return err
		},
		"Tree": func(s *editor.Service, _ workspace.Path) error {
			_, err := s.Tree(context.Background())
			return err
		},
		"Overview": func(s *editor.Service, _ workspace.Path) error {
			_, err := s.Overview(context.Background(), false)
			return err
		},
		"Changes": func(s *editor.Service, _ workspace.Path) error {
			_, err := s.Changes(context.Background())
			return err
		},
	}
	for second, run := range seconds {
		t.Run(second, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := mustPath(t, name)
				unblock := make(chan struct{})
				r := &fakeRepo{
					statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}},
					onStatus: func(_ context.Context, n int) {
						if n == 0 {
							<-unblock
						}
					},
				}
				f := &fakeFiles{reads: map[string]readResult{name: {doc: document(t, p, "x\n")}}}
				c := config(r, f)
				s := newService(t, c)

				first := make(chan error, 1)
				go func() {
					_, err := s.Open(context.Background(), p)
					first <- err
				}()
				synctest.Wait()

				start := time.Now()
				err := run(s, p)
				ref := asRefusal(t, err)
				require.Equal(t, editor.Busy, ref.Reason)
				require.Equal(t, "busy with open; try again", ref.Message)
				require.Equal(t, start.Add(c.LockWait), time.Now(), "the second call waited LockWait")
				require.Len(t, r.Calls(), 0, "the first Status is still running and the second call made none")

				close(unblock)
				require.NoError(t, <-first)
			})
		})
	}
}

func TestBusyRequestContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		unblock := make(chan struct{})
		r := &fakeRepo{
			statuses: []statusResult{{st: status("dev")}},
			tracked:  map[string]bool{name: true},
			onStatus: func(_ context.Context, n int) {
				if n == 0 {
					<-unblock
				}
			},
		}
		f := &fakeFiles{listing: workspace.Listing{}}
		s := newService(t, config(r, f))

		first := make(chan error, 1)
		go func() {
			_, err := s.Tree(context.Background())
			first <- err
		}()
		synctest.Wait()

		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := s.Open(ctx, p)
		ref := asRefusal(t, err)
		require.Equal(t, editor.Busy, ref.Reason)
		require.Equal(t, "busy with tree; try again", ref.Message)
		require.Equal(t, start.Add(time.Second), time.Now(), "the wait ends with the request's context")

		close(unblock)
		require.NoError(t, <-first)
	})
}

// TestSerialisation runs many operations at once, outside synctest so that
// the race detector sees real concurrency, and checks that no two of them
// ever touch the working copy at the same time.
func TestSerialisation(t *testing.T) {
	t.Parallel()
	const name = "docs/guide.md"
	p := mustPath(t, name)
	flight := &inflight{}
	r := &fakeRepo{
		flight:   flight,
		statuses: []statusResult{{st: status("dev", entry(name, "modified", "M"))}},
	}
	written := document(t, p, "mine\n")
	f := &fakeFiles{
		flight:  flight,
		listing: workspace.Listing{Entries: []workspace.Entry{{Path: p}}},
		reads:   map[string]readResult{name: {doc: document(t, p, "x\n")}},
		write: func(workspace.Path, string, string) (workspace.Document, error) {
			return written, nil
		},
	}
	c := config(r, f)
	c.LockWait = time.Hour // nothing here should ever be busy
	s := newService(t, c)

	const n = 64
	results := make(chan error, n)
	var start sync.WaitGroup
	start.Add(1)
	for i := range n {
		go func() {
			start.Wait()
			var err error
			switch i % 3 {
			case 0:
				_, err = s.Open(context.Background(), p)
			case 1:
				_, err = s.Save(context.Background(), editor.SaveRequest{Path: p, View: "dev", Base: "b", Text: fmt.Sprint(i)})
			default:
				_, err = s.Tree(context.Background())
			}
			results <- err
		}()
	}
	start.Done()
	for range n {
		require.NoError(t, <-results)
	}
	require.Equal(t, 1, flight.Max(), "two operations touched the working copy at once")
}

// TestReleaseOnEveryPath checks that a method returning early, with a
// refusal or a failure, still releases the semaphore for the next one.
func TestReleaseOnEveryPath(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const name = "docs/guide.md"
		p := mustPath(t, name)
		r := &fakeRepo{statuses: []statusResult{
			{err: &repo.Error{Op: "status", Kind: repo.Locked}},
			{st: status("feature")},
			{err: &repo.Error{Op: "status", Kind: repo.Internal}},
			{st: status("dev", entry(name, "untracked", "?"))},
			{st: status("dev", entry(name, "modified", "M"))},
		}}
		f := &fakeFiles{reads: map[string]readResult{name: {doc: document(t, p, "x\n")}}}
		s := newService(t, config(r, f))
		start := time.Now()

		_, err := s.Open(t.Context(), p)
		require.Equal(t, editor.Locked, asRefusal(t, err).Reason)
		_, err = s.Save(t.Context(), editor.SaveRequest{Path: p, View: "dev"})
		require.Equal(t, editor.ViewChanged, asRefusal(t, err).Reason)
		_, err = s.Tree(t.Context())
		require.Error(t, err)
		_, err = s.Save(t.Context(), editor.SaveRequest{Path: p, View: "dev"})
		require.Equal(t, editor.NotEditable, asRefusal(t, err).Reason)
		_, err = s.Open(t.Context(), p)
		require.NoError(t, err)
		require.Equal(t, start, time.Now(), "no call waited for the semaphore")
	})
}

func TestOverviewAndChangesHoldTheSemaphore(t *testing.T) {
	t.Parallel()
	firsts := map[string]func(s *editor.Service) error{
		"overview": func(s *editor.Service) error {
			_, err := s.Overview(context.Background(), false)
			return err
		},
		"changes": func(s *editor.Service) error {
			_, err := s.Changes(context.Background())
			return err
		},
	}
	for op, first := range firsts {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				unblock := make(chan struct{})
				r := &fakeRepo{
					statuses: []statusResult{{st: status("dev")}},
					onStatus: func(_ context.Context, n int) {
						if n == 0 {
							<-unblock
						}
					},
				}
				s := newService(t, config(r, &fakeFiles{}))

				done := make(chan error, 1)
				go func() { done <- first(s) }()
				synctest.Wait()

				_, err := s.Tree(context.Background())
				ref := asRefusal(t, err)
				require.Equal(t, editor.Busy, ref.Reason)
				require.Equal(t, "busy with "+op+"; try again", ref.Message)

				close(unblock)
				require.NoError(t, <-done)
				_, err = s.Tree(context.Background())
				require.NoError(t, err, "the semaphore was released")
			})
		})
	}
}
