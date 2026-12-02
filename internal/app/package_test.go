package app_test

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

type sourceFile struct {
	name string
	file *ast.File
	fset *token.FileSet
	// local is the name each import is used by, keyed by import path.
	local map[string]string
}

func parseSources(t *testing.T) []sourceFile {
	t.Helper()
	names, err := fs.Glob(sources, "*.go")
	require.NoError(t, err)
	var files []sourceFile
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := sources.ReadFile(name)
		require.NoError(t, err)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		require.NoError(t, err)
		local := map[string]string{}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			l := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				l = imp.Name.Name
			}
			require.NotEqual(t, ".", l, "%s dot-imports %s", name, path)
			local[path] = l
		}
		files = append(files, sourceFile{name: name, file: f, fset: fset, local: local})
	}
	require.NotEmpty(t, files)
	return files
}

func exprString(t *testing.T, e ast.Expr) string {
	t.Helper()
	var b strings.Builder
	require.NoError(t, format.Node(&b, token.NewFileSet(), e))
	return b.String()
}

// TestOnlyOSGoNamesTheOS checks that outside os.go no file names the OS
// edge: crypto/rand, time.Now, time.NewTimer, os.OpenRoot, net.Dialer,
// host.IPNetwork{} or host.OSFilesystem{}, and that no file at
// all reaches the process, the clock, the network or the real filesystem
// directly. It covers this package only: the rest of the module is held to
// the same rule by its own package tests and by review.
func TestOnlyOSGoNamesTheOS(t *testing.T) {
	t.Parallel()
	osFile := map[string]bool{
		"time.Now": true, "time.NewTimer": true, "os.OpenRoot": true,
		"host.IPNetwork": true, "host.OSFilesystem": true, "net.Dialer": true,
	}
	never := map[string]bool{
		"os.Getenv": true, "os.LookupEnv": true, "os.Environ": true, "os.Getwd": true,
		"os.Open": true, "os.OpenFile": true, "os.Create": true, "os.ReadFile": true, "os.WriteFile": true,
		"os.Stat": true, "os.Lstat": true, "os.ReadDir": true, "os.MkdirAll": true, "os.Mkdir": true,
		"os.Remove": true, "os.RemoveAll": true, "os.Rename": true, "os.DirFS": true,
		"os.Args": true, "os.Exit": true, "os.Stdin": true, "os.Stdout": true, "os.Stderr": true,
		"time.Since": true, "time.Sleep": true, "time.After": true, "time.NewTicker": true,
		"net.Dial": true, "net.Listen": true, "exec.Command": true, "exec.CommandContext": true, "signal.Notify": true,
		"filepath.Abs": true, "filepath.EvalSymlinks": true, "filepath.Walk": true, "filepath.WalkDir": true, "filepath.Glob": true,
	}
	foundOS := false
	for _, sf := range parseSources(t) {
		isOS := sf.name == "os.go"
		foundOS = foundOS || isOS
		if !isOS {
			_, ok := sf.local["crypto/rand"]
			require.False(t, ok, "%s imports crypto/rand", sf.name)
		}
		// pkg maps a file's local import name back to the package's own
		// name, so that a renamed import is still caught.
		pkg := map[string]string{}
		for path, l := range sf.local {
			pkg[l] = path[strings.LastIndex(path, "/")+1:]
		}
		ast.Inspect(sf.file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || pkg[id.Name] == "" {
				return true
			}
			name := pkg[id.Name] + "." + sel.Sel.Name
			pos := sf.fset.Position(sel.Pos())
			require.False(t, never[name], "%s uses %s at %s", sf.name, name, pos)
			if !isOS {
				require.False(t, osFile[name], "%s names %s at %s; only os.go may", sf.name, name, pos)
			}
			return true
		})
	}
	require.True(t, foundOS, "os.go is missing")
}

// TestPackageShape checks that the package has no init function, that its
// only package-level vars are compile-time interface checks, and that Host's
// humus.IPNetwork is its only embedded field.
func TestPackageShape(t *testing.T) {
	t.Parallel()
	checks := map[string]bool{}
	var embeds []string
	for _, sf := range parseSources(t) {
		for _, decl := range sf.file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				require.False(t, fd.Recv == nil && fd.Name.Name == "init", "%s has an init function", sf.name)
				continue
			}
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					if gd.Tok != token.VAR {
						continue
					}
					require.Len(t, spec.Values, len(spec.Names), "%s: package-level var without a value", sf.name)
					for i, id := range spec.Names {
						switch id.Name {
						case "_":
							checks["var _ "+exprString(t, spec.Type)+" = "+exprString(t, spec.Values[i])] = true
						default:
							require.Fail(t, "unexpected package-level var", "%s: %s", sf.name, id.Name)
						}
					}
				case *ast.TypeSpec:
					st, ok := spec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, field := range st.Fields.List {
						if len(field.Names) == 0 {
							embeds = append(embeds, spec.Name.Name+"."+exprString(t, field.Type))
						}
					}
				}
			}
		}
	}
	require.Equal(t, map[string]bool{
		"var _ humus.Network = Host{}":                     true,
		"var _ httpserver.Network = Host{}":                true,
		"var _ Files = host.OSFilesystem{}":                true,
		"var _ atomicrpc.Dialer = OSSockets{}":             true,
		"var _ bootstrap.Sidecar = (*sidecarAdapter)(nil)": true,
		"var _ editor.Repo = (*atomicrpc.Repo)(nil)":       true,
	}, checks)
	require.Equal(t, []string{"Host.humus.IPNetwork"}, embeds)
}
