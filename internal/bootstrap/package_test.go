package bootstrap_test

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

// TestPackageBoundary checks design §2.2 for internal/bootstrap: the only
// package of the module it imports is internal/repo, the only package outside
// the standard library is bedrock/config, the only os function it names is
// os.SameFile, and it has no package-level vars and no init function.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{
		"github.com/Zaba505/atomic-doc-editor-poc/internal/repo": true,
		"github.com/z5labs/bedrock/config":                       true,
	}

	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	var files int
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)

		osName := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				require.True(t, allowed[path], "%s imports %s", name, path)
			}
			if path == "os" {
				osName = "os"
				if imp.Name != nil {
					osName = imp.Name.Name
				}
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || osName == "" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == osName {
				require.Equal(t, "SameFile", sel.Sel.Name, "%s uses os.%s at %s", name, sel.Sel.Name, fset.Position(sel.Pos()))
			}
			return true
		})

		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				require.False(t, d.Recv == nil && d.Name.Name == "init", "%s has an init function", name)
			case *ast.GenDecl:
				require.NotEqual(t, token.VAR, d.Tok, "%s has a package-level var", name)
			}
		}
	}
	require.NotZero(t, files)
}
