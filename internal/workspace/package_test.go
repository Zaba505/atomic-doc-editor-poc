package workspace_test

import (
	"embed"
	"go/ast"
	"go/format"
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

// TestPackageBoundary checks that no non-test file in the package has an init
// function or declares a package-level var besides the seven sentinels, the
// hidden-name table and Tree's compile-time check against *os.Root, and that
// the pure files, path.go and codec.go, import only the standard library and
// nothing that does I/O.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	forbidden := map[string]bool{"os": true, "io/ioutil": true, "net": true, "net/http": true, "syscall": true}
	sentinels := map[string]bool{
		"ErrInvalidPath": true, "ErrHidden": true, "ErrNotText": true,
		"ErrNotRegular": true, "ErrTooLarge": true, "ErrStale": true, "ErrReadOnly": true,
	}
	tables := map[string]bool{"hiddenNames": true}

	pure := map[string]bool{"path.go": true, "codec.go": true}

	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	foundSentinels := map[string]bool{}
	foundTreeCheck := false
	foundPure := map[string]bool{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		foundPure[name] = pure[name]
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)

		for _, imp := range f.Imports {
			if !pure[name] {
				break
			}
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			first, _, _ := strings.Cut(path, "/")
			require.NotContains(t, first, ".", "%s imports %s, which is not the standard library", name, path)
			require.False(t, forbidden[path] || strings.HasPrefix(path, "os/"), "%s imports %s", name, path)
		}

		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				require.False(t, fd.Recv == nil && fd.Name.Name == "init", "%s has an init function", name)
				continue
			}
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				require.Len(t, vs.Values, len(vs.Names), "%s: package-level var without a value", name)
				for i, id := range vs.Names {
					switch {
					case sentinels[id.Name]:
						foundSentinels[id.Name] = true
						require.True(t, isCall(vs.Values[i], "errors", "New"), "%s: %s is not errors.New", name, id.Name)
					case id.Name == "_":
						require.False(t, foundTreeCheck, "%s: a second blank package-level var", name)
						foundTreeCheck = true
						require.Equal(t, "Tree", exprString(t, vs.Type), "%s: the blank var is not a Tree", name)
						require.Equal(t, "(*os.Root)(nil)", exprString(t, vs.Values[i]), "%s: the blank var is not *os.Root", name)
					case tables[id.Name]:
						lit, ok := vs.Values[i].(*ast.CompositeLit)
						require.True(t, ok, "%s: %s is not a literal table", name, id.Name)
						arr, ok := lit.Type.(*ast.ArrayType)
						require.True(t, ok && arr.Len != nil, "%s: %s is not a fixed-size array", name, id.Name)
					default:
						require.Fail(t, "unexpected package-level var", "%s: %s is neither a sentinel nor a table", name, id.Name)
					}
				}
			}
		}
	}
	require.Equal(t, sentinels, foundSentinels)
	require.True(t, foundTreeCheck, "var _ Tree = (*os.Root)(nil) is missing")
	for name := range pure {
		require.True(t, foundPure[name], "%s is missing", name)
	}
}

// TestNoDirectDiskAccess checks that no non-test file calls os's file,
// directory or working-directory API, or a path/filepath function that reads
// the disk, so disk access can only go through the Tree passed to New.
func TestNoDirectDiskAccess(t *testing.T) {
	t.Parallel()
	forbidden := map[string]bool{
		"Open": true, "OpenFile": true, "Create": true, "ReadFile": true, "WriteFile": true,
		"Stat": true, "Lstat": true, "Chmod": true, "Rename": true, "Remove": true,
		"RemoveAll": true, "MkdirAll": true, "OpenRoot": true, "Mkdir": true, "ReadDir": true,
		"Symlink": true, "Link": true, "Truncate": true, "DirFS": true, "OpenInRoot": true,
		"CreateTemp": true, "MkdirTemp": true, "Readlink": true, "Chown": true, "Lchown": true,
		"Chtimes": true, "Getwd": true, "Chdir": true, "NewFile": true, "CopyFS": true,
	}
	// path/filepath's functions that touch the disk, rather than the string
	// helpers this package uses.
	forbiddenFilepath := map[string]bool{
		"Walk": true, "WalkDir": true, "Glob": true, "EvalSymlinks": true, "Abs": true,
	}
	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)
		banned := map[string]map[string]bool{}
		for _, imp := range f.Imports {
			var pkg, local string
			switch imp.Path.Value {
			case `"os"`:
				pkg, local = "os", "os"
			case `"path/filepath"`:
				pkg, local = "path/filepath", "filepath"
			default:
				continue
			}
			if imp.Name != nil {
				local = imp.Name.Name
			}
			require.NotEqual(t, ".", local, "%s dot-imports %s", name, pkg)
			if pkg == "os" {
				banned[local] = forbidden
			} else {
				banned[local] = forbiddenFilepath
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if ok && banned[id.Name] != nil {
				require.False(t, banned[id.Name][sel.Sel.Name], "%s: uses %s.%s at %s", name, id.Name, sel.Sel.Name, fset.Position(sel.Pos()))
			}
			return true
		})
	}
}

func exprString(t *testing.T, e ast.Expr) string {
	var b strings.Builder
	require.NoError(t, format.Node(&b, token.NewFileSet(), e))
	return b.String()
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
