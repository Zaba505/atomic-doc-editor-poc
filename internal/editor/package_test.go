package editor_test

import (
	"embed"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/editor"
)

// sources is this package's own Go files, embedded so that the test reads no
// disk at run time.
//
//go:embed *.go
var sources embed.FS

// TestPackageBoundary checks design §2.2 and §3.4 for internal/editor: it
// imports only the standard library, internal/repo and internal/workspace;
// it has no init function and no package-level var but the compile-time
// check that *workspace.Workspace is a Files; it names no clock or timer of
// package time.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{
		"github.com/Zaba505/atomic-doc-editor-poc/internal/repo":      true,
		"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace": true,
	}
	clock := map[string]bool{"After": true, "AfterFunc": true, "NewTimer": true, "NewTicker": true, "Tick": true, "Sleep": true, "Now": true, "Since": true, "Until": true}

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

		timeName := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				require.True(t, allowed[path], "%s imports %s", name, path)
			}
			require.NotContains(t, []string{"os", "net", "net/http", "math/rand", "math/rand/v2", "crypto/rand", "log", "log/slog"}, path, "%s imports %s", name, path)
			require.False(t, strings.HasPrefix(path, "os/"), "%s imports %s", name, path)
			if path == "time" {
				timeName = "time"
				if imp.Name != nil {
					timeName = imp.Name.Name
				}
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || timeName == "" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == timeName {
				require.False(t, clock[sel.Sel.Name], "%s uses time.%s at %s", name, sel.Sel.Name, fset.Position(sel.Pos()))
			}
			return true
		})

		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				require.False(t, d.Recv == nil && d.Name.Name == "init", "%s has an init function", name)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if d.Tok == token.VAR {
								require.Equal(t, "_", id.Name, "%s has a package-level var %s", name, id.Name)
							}
						}
					}
				}
			}
		}
	}
	require.NotZero(t, files)
}

// methods returns the names of interface type T's methods.
func methods[T any]() []string {
	typ := reflect.TypeFor[T]()
	var names []string
	for i := range typ.NumMethod() {
		names = append(names, typ.Method(i).Name)
	}
	return names
}

func TestInterfaces(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"CreateView", "Push", "Record", "Remotes", "Status", "SwitchView", "Tracked", "Views"}, methods[editor.Repo]())
	require.Equal(t, []string{"List", "Read", "Stat", "Write"}, methods[editor.Files]())
}

// TestViewMethods checks that the switch and the create take nothing but
// names, so no caller can ask atomic to force, stash or switch while
// creating (D4, D5).
func TestViewMethods(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[editor.Repo]()
	sw, ok := typ.MethodByName("SwitchView")
	require.True(t, ok)
	require.Equal(t, "func(context.Context, string) error", sw.Type.String())
	cr, ok := typ.MethodByName("CreateView")
	require.True(t, ok)
	require.Equal(t, "func(context.Context, string, string) error", cr.Type.String())
}

// TestPushMethods checks that Push and Remotes match *atomicrpc.Repo's
// signatures (§2.3).
func TestPushMethods(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[editor.Repo]()
	push, ok := typ.MethodByName("Push")
	require.True(t, ok)
	require.Equal(t, "func(context.Context, repo.PushRequest) (repo.PushResult, error)", push.Type.String())
	remotes, ok := typ.MethodByName("Remotes")
	require.True(t, ok)
	require.Equal(t, "func(context.Context) ([]repo.Remote, error)", remotes.Type.String())
}

func TestConfigFields(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[editor.Config]()
	var fields []string
	for i := range typ.NumField() {
		fields = append(fields, typ.Field(i).Name)
	}
	require.Equal(t, []string{"Repo", "Files", "Now", "Lifetime", "Cloned", "LockWait", "RPCTimeout", "PushTimeout", "RequestTimeout"}, fields)
}
