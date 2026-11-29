package atomiccli_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

type ctxKey struct{}

func TestRunnerFunc(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), ctxKey{}, "probe")
	want := atomiccli.Cmd{
		Path: "/bin/atomic",
		Args: []string{"--no-color", "status"},
		Dir:  "/work",
		Env:  []string{"HOME=/home"},
	}
	wantRes := atomiccli.Result{Stdout: []byte("out"), ExitCode: 3}

	var gotCtx context.Context
	var gotCmd atomiccli.Cmd
	var r atomiccli.Runner = atomiccli.RunnerFunc(func(ctx context.Context, c atomiccli.Cmd) (atomiccli.Result, error) {
		gotCtx, gotCmd = ctx, c
		return wantRes, nil
	})

	res, err := r.Run(ctx, want)
	require.NoError(t, err)
	require.Equal(t, wantRes, res)
	require.Equal(t, ctx, gotCtx)
	require.Equal(t, "probe", gotCtx.Value(ctxKey{}))
	require.Equal(t, want, gotCmd)
}
