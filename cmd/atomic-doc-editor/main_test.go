package main

import (
	_ "embed"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// mainSource is main.go, embedded so that the test reads no disk at run
// time.
//
//go:embed main.go
var mainSource []byte

// TestMainIsOnlyTheEdge checks that main.go declares nothing but main, and
// that main's body is exactly the call to humus.MainOn (design §6).
func TestMainIsOnlyTheEdge(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", mainSource, parser.SkipObjectResolution)
	require.NoError(t, err)

	var funcs []*ast.FuncDecl
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			funcs = append(funcs, d)
		case *ast.GenDecl:
			require.Equal(t, token.IMPORT, d.Tok, "main.go declares a %s", d.Tok)
		}
	}
	require.Len(t, funcs, 1)
	fn := funcs[0]
	require.Nil(t, fn.Recv)
	require.Equal(t, "main", fn.Name.Name)

	var body strings.Builder
	require.NoError(t, format.Node(&body, fset, fn.Body))
	require.Equal(t, "{\n\thumus.MainOn(app.Acquire, app.Init, append(httpserver.Defaults(), humus.WithDrain(nil))...)\n}", body.String())
}
