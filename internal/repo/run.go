package repo

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// Runner is what repo needs from atomiccli. *atomiccli.Client implements it.
type Runner interface {
	Run(ctx context.Context, dir string, cmd atomiccli.Command) (atomiccli.Result, error)
}

// Repo is one working copy. Its methods run one atomic command at a time
// behind an internal mutex, held for that command only. Atomicity across
// several steps is the editor's job (design §3.4).
//
// Nothing is cached: every call runs atomic again.
type Repo struct {
	r   Runner
	dir string
	mu  sync.Mutex
}

// Open returns the Repo for the working copy at dir. It does no I/O.
//
// r is required, and dir must be absolute and equal to filepath.Clean(dir).
// Otherwise Open returns an error and no Repo. The error never repeats dir.
func Open(r Runner, dir string) (*Repo, error) {
	switch {
	case r == nil:
		return nil, errors.New("repo: open: runner is nil")
	case !filepath.IsAbs(dir):
		return nil, errors.New("repo: open: dir must be an absolute path")
	case filepath.Clean(dir) != dir:
		return nil, errors.New("repo: open: dir must be a clean path")
	}
	return &Repo{r: r, dir: dir}, nil
}

// run runs exactly one atomic command in the working copy, holding the mutex
// for that command only. A runner error or non-zero exit comes back
// classified, with op as its Op.
func (r *Repo) run(ctx context.Context, op string, cmd atomiccli.Command) (atomiccli.Result, error) {
	r.mu.Lock()
	res, err := r.r.Run(ctx, r.dir, cmd)
	r.mu.Unlock()
	if err != nil {
		return res, classify(op, res, err)
	}
	return res, nil
}
