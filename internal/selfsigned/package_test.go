package selfsigned_test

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

const module = "github.com/Zaba505/atomic-doc-editor-poc"

type source struct {
	name string
	test bool
	file *ast.File
	fset *token.FileSet
}

func parseSources(t *testing.T) []source {
	t.Helper()
	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	var out []source
	for _, name := range names {
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)
		out = append(out, source{name: name, test: strings.HasSuffix(name, "_test.go"), file: f, fset: fset})
	}
	require.NotEmpty(t, out)
	return out
}

// TestImports checks that no file in the package, tests included, imports
// crypto/rand, testing/cryptotest or anything from this module, and that the
// non-test files import only the standard library and nothing that reaches the
// disk, the process or a logger.
func TestImports(t *testing.T) {
	t.Parallel()
	forbidden := map[string]bool{"crypto/rand": true, "testing/cryptotest": true}
	forbiddenProd := map[string]bool{"os": true, "io/ioutil": true, "log": true, "log/slog": true, "syscall": true}
	for _, s := range parseSources(t) {
		for _, imp := range s.file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			require.False(t, forbidden[path], "%s imports %s", s.name, path)
			require.False(t, path == module || strings.HasPrefix(path, module+"/"), "%s imports %s, which is in this module", s.name, path)
			if s.test {
				continue
			}
			first, _, _ := strings.Cut(path, "/")
			require.NotContains(t, first, ".", "%s imports %s, which is not the standard library", s.name, path)
			require.False(t, forbiddenProd[path], "%s imports %s", s.name, path)
		}
	}
}

// TestExports checks that the package exports exactly New, Fingerprint and
// the three sentinels with their error texts, that those sentinels are the
// only package-level vars in package selfsigned, its in-package test files
// included, and that it has no init function. The external selfsigned_test
// package, this file, is exempt from the var check: //go:embed needs the
// package-level sources var above, which is never written.
func TestExports(t *testing.T) {
	t.Parallel()
	sentinels := map[string]string{
		"ErrNoHosts":     "selfsigned: no hosts",
		"ErrInvalidHost": "selfsigned: host is neither an IP address nor a DNS name",
		"ErrZeroSerial":  "selfsigned: zero serial number",
	}
	wantExported := map[string]bool{"New": true, "Fingerprint": true, "ErrNoHosts": true, "ErrInvalidHost": true, "ErrZeroSerial": true}

	exported := map[string]bool{}
	foundSentinels := map[string]string{}
	for _, s := range parseSources(t) {
		external := s.file.Name.Name == "selfsigned_test"
		for _, decl := range s.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				require.False(t, d.Recv == nil && d.Name.Name == "init", "%s has an init function", s.name)
				if !s.test && d.Recv == nil && d.Name.IsExported() {
					exported[d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch sp := spec.(type) {
					case *ast.TypeSpec:
						if !s.test && sp.Name.IsExported() {
							exported[sp.Name.Name] = true
						}
					case *ast.ValueSpec:
						for i, id := range sp.Names {
							if !s.test && id.IsExported() {
								exported[id.Name] = true
							}
							if d.Tok != token.VAR || external {
								continue
							}
							want, ok := sentinels[id.Name]
							require.True(t, ok && !s.test, "%s: package-level var %s is not one of the three sentinels", s.name, id.Name)
							require.Len(t, sp.Values, len(sp.Names), "%s: %s has no value", s.name, id.Name)
							require.Equal(t, want, errorsNewText(t, sp.Values[i]), "%s: %s", s.name, id.Name)
							foundSentinels[id.Name] = want
						}
					}
				}
			}
		}
	}
	require.Equal(t, wantExported, exported)
	require.Equal(t, sentinels, foundSentinels)
}

// TestNoHost checks that no non-test file reads the clock or the process,
// and that no test draws from math/rand/v2's global source.
func TestNoHost(t *testing.T) {
	t.Parallel()
	forbiddenTime := map[string]bool{
		"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
		"AfterFunc": true, "NewTimer": true, "NewTicker": true, "Tick": true,
	}
	// math/rand/v2's constructors and types; every other exported function
	// draws from the global source.
	allowedRand := map[string]bool{
		"NewChaCha8": true, "ChaCha8": true, "New": true, "Rand": true,
		"NewPCG": true, "PCG": true, "NewZipf": true, "Zipf": true, "Source": true,
	}
	for _, s := range parseSources(t) {
		locals := map[string]string{}
		for _, imp := range s.file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			local := path[strings.LastIndex(path, "/")+1:]
			if path == "math/rand/v2" {
				local = "rand"
			}
			if imp.Name != nil {
				local = imp.Name.Name
			}
			require.NotEqual(t, ".", local, "%s dot-imports %s", s.name, path)
			locals[local] = path
		}
		ast.Inspect(s.file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			pos := s.fset.Position(sel.Pos())
			switch locals[id.Name] {
			case "time":
				require.False(t, !s.test && forbiddenTime[sel.Sel.Name], "%s: uses time.%s", pos, sel.Sel.Name)
			case "math/rand/v2", "math/rand":
				require.True(t, allowedRand[sel.Sel.Name], "%s: uses %s.%s, which draws from the global source", pos, id.Name, sel.Sel.Name)
			}
			return true
		})
	}
}

func errorsNewText(t *testing.T, e ast.Expr) string {
	t.Helper()
	call, ok := e.(*ast.CallExpr)
	require.True(t, ok, "not a call")
	sel, ok := call.Fun.(*ast.SelectorExpr)
	require.True(t, ok, "not errors.New")
	pkg, ok := sel.X.(*ast.Ident)
	require.True(t, ok && pkg.Name == "errors" && sel.Sel.Name == "New", "not errors.New")
	require.Len(t, call.Args, 1)
	lit, ok := call.Args[0].(*ast.BasicLit)
	require.True(t, ok && lit.Kind == token.STRING, "errors.New without a string literal")
	text, err := strconv.Unquote(lit.Value)
	require.NoError(t, err)
	return text
}
