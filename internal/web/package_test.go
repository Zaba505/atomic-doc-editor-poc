package web_test

import (
	"context"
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
	"github.com/Zaba505/atomic-doc-editor-poc/internal/web"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/workspace"
)

// sources is this package's own Go files, embedded so that the test reads no
// disk at run time.
//
//go:embed *.go
var sources embed.FS

// TestPackageBoundary checks CLAUDE.md and design §2.2 for internal/web:
//   - it imports neither os, nor any of os's subpackages, nor internal/app,
//     and so uses none of os's file API;
//   - it never names slog.Default, slog.SetDefault or package log;
//   - it has no init function;
//   - its package-level vars are only the embed.FS, §5.1's typed paths and
//     query parameters, the setup pages' (sidecar design §12.8), and sentinel
//     errors.
func TestPackageBoundary(t *testing.T) {
	t.Parallel()
	banned := map[string]bool{
		"os":  true,
		"log": true,
		"github.com/Zaba505/atomic-doc-editor-poc/internal/app": true,
	}
	vars := map[string]bool{
		"files":    true, // the embed.FS
		"FilePath": true, "Home": true, "File": true, "TreePath": true, "Changes": true,
		"Views": true, "CurrentView": true, "Push": true, "Asset": true, "Static": true,
		"AllViews": true, "Switched": true, "Closed": true,
		"Content": true, "Base": true, "View": true, "Message": true, // the editor's and record form's fields
		"NewView": true, "From": true, "To": true, "OpenField": true, "ViewName": true, "SwitchToIt": true, // the view forms' path and fields
		"SetupHome": true, "SetupProjects": true, "SetupViews": true, "SetupClone": true, "SetupStatus": true, // the setup pages' paths
		"WorkspaceParam": true, "ProjectParam": true, "ViewParam": true, // the setup pages' query parameters
		"WorkspaceField": true, "ProjectField": true, "ViewField": true, // the clone form's fields
		"ErrNoSetup": true, "ErrInvalidOptions": true, "errNoAsset": true,
		"errNoSession": true, "errNotHTMX": true, "errCrossOrigin": true,
		"errSetupNotFinished": true,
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

		slogName := ""
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			require.False(t, banned[path] || strings.HasPrefix(path, "os/"), "%s imports %s", name, path)
			if path == "log/slog" {
				slogName = "slog"
				if imp.Name != nil {
					slogName = imp.Name.Name
				}
			}
		}

		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || slogName == "" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == slogName {
				require.NotContains(t, []string{"Default", "SetDefault"}, sel.Sel.Name, "%s uses slog.%s at %s", name, sel.Sel.Name, fset.Position(sel.Pos()))
			}
			return true
		})

		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				require.False(t, d.Recv == nil && d.Name.Name == "init", "%s has an init function", name)
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					for _, id := range spec.(*ast.ValueSpec).Names {
						require.True(t, vars[id.Name], "%s has a package-level var %s", name, id.Name)
					}
				}
			}
		}
	}
	require.NotZero(t, files)
}

func TestEditorInterface(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[web.Editor]()
	var methods []string
	for i := range typ.NumMethod() {
		methods = append(methods, typ.Method(i).Name)
	}
	require.Equal(t, []string{"Changes", "CreateView", "Open", "Overview", "Push", "PushPlan", "Record", "Save", "SwitchView", "Tree"}, methods)

	open, ok := typ.MethodByName("Open")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, workspace.Path) (editor.OpenFile, error)](), open.Type)
	save, ok := typ.MethodByName("Save")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, editor.SaveRequest) (editor.OpenFile, error)](), save.Type)
	changes, ok := typ.MethodByName("Changes")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context) (editor.ChangesView, error)](), changes.Type)
	record, ok := typ.MethodByName("Record")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, editor.RecordRequest) (editor.Recorded, error)](), record.Type)
	overview, ok := typ.MethodByName("Overview")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, bool) (editor.Overview, error)](), overview.Type)
	switchView, ok := typ.MethodByName("SwitchView")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, editor.SwitchRequest) (editor.Switched, error)](), switchView.Type)
	createView, ok := typ.MethodByName("CreateView")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, editor.CreateViewRequest) (editor.CreatedView, error)](), createView.Type)
	pushPlan, ok := typ.MethodByName("PushPlan")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context) (editor.PushPlan, error)](), pushPlan.Type)
	push, ok := typ.MethodByName("Push")
	require.True(t, ok)
	require.Equal(t, reflect.TypeFor[func(context.Context, editor.PushRequest) (editor.Pushed, error)](), push.Type)
}

func TestSetupOptionsFields(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[web.SetupOptions]()
	var fields []string
	for i := range typ.NumField() {
		fields = append(fields, typ.Field(i).Name)
	}
	require.Equal(t, []string{"Client", "Ready", "RPCTimeout", "Port", "Token", "MaxFileBytes"}, fields)
}

func TestOptionsFields(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[web.Options]()
	var fields []string
	for i := range typ.NumField() {
		fields = append(fields, typ.Field(i).Name)
	}
	require.Equal(t, []string{"Editor", "Port", "Token", "MaxFileBytes", "Project", "WorkDir", "Warnings"}, fields)
}
