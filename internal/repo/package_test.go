package repo_test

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

// TestPackageBoundary checks design §2.2 for internal/repo: it imports only
// the standard library and, following the dependency direction repo →
// atomiccli, this module's internal/atomiccli; none of os, os/exec, net or
// net/http; and its only package-level vars are the four sentinels and
// compiled regular expressions.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	forbidden := map[string]bool{"os": true, "os/exec": true, "net": true, "net/http": true}
	const atomiccliPath = "github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	sentinels := map[string]bool{"ErrNoIdentity": true, "ErrIdentityNotFound": true, "ErrInvalidViewName": true, "ErrSchema": true}

	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	var files int
	foundSentinels := map[string]bool{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)

		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			if path == atomiccliPath {
				continue
			}
			first, _, _ := strings.Cut(path, "/")
			require.NotContains(t, first, ".", "%s imports %s, which is not the standard library", name, path)
			require.False(t, forbidden[path], "%s imports %s", name, path)
		}

		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				require.Len(t, vs.Values, len(vs.Names), "%s: package-level var without a value", name)
				for i, id := range vs.Names {
					if sentinels[id.Name] {
						foundSentinels[id.Name] = true
						require.True(t, isCall(vs.Values[i], "errors", "New"), "%s: %s is not errors.New", name, id.Name)
						continue
					}
					require.True(t, isCall(vs.Values[i], "regexp", "MustCompile"), "%s: package-level var %s is neither a sentinel nor a compiled regular expression", name, id.Name)
				}
			}
		}
	}
	require.NotZero(t, files)
	require.Equal(t, sentinels, foundSentinels)
}

func isCall(e ast.Expr, pkg, fn string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != fn {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
