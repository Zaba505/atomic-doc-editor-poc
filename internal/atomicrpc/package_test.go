package atomicrpc_test

import (
	"embed"
	"go/ast"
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

// TestPackageBoundary checks SD10 and CLAUDE.md for internal/atomicrpc: the
// package never reaches the network itself. It names nothing from net but
// net.Conn, so it cannot call net.Dial, use a net.Dialer or net.Listen.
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
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)

		netName := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			require.NotEqual(t, "net/http", path, name)
			require.NotEqual(t, "os", path, name)
			if path == "net" {
				netName = "net"
				if imp.Name != nil {
					netName = imp.Name.Name
				}
			}
		}
		if netName == "" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == netName {
				require.Equal(t, "Conn", sel.Sel.Name, "%s uses net.%s", name, sel.Sel.Name)
			}
			return true
		})
	}
	require.NotZero(t, files)
}
