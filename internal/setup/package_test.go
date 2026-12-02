package setup_test

import (
	"embed"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// sources is this package's own Go files, embedded so that the test reads no
// disk at run time.
//
//go:embed *.go
var sources embed.FS

// TestPackageBoundary checks §12.8 for internal/setup: it is vocabulary, and
// imports neither gRPC nor the generated setuppb.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var files int
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			require.False(t, strings.HasPrefix(path, "google.golang.org/grpc"), "%s imports %s", name, path)
			require.False(t, strings.HasPrefix(path, "google.golang.org/protobuf"), "%s imports %s", name, path)
			require.False(t, strings.HasPrefix(path, "github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"), "%s imports %s", name, path)
		}
	}
	require.NotZero(t, files)
}
