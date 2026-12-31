package demo

import (
	"embed"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//go:embed run_example.go process.go
var walkthrough embed.FS

// CheckExamples checks the native client against the driver's own recipes and shared lifecycle walkthrough.
func CheckExamples(t *testing.T, client any) {
	t.Helper()
	shared := exampleCalls(t, walkthrough)
	calls := exampleCalls(t, os.DirFS("."))
	typ := reflect.TypeOf(client)
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		assert.True(t, calls[name] || shared[name], "missing example for %s.%s", typ, name)
	}
}

func exampleCalls(t *testing.T, dir fs.FS) map[string]bool {
	t.Helper()
	files, err := fs.Glob(dir, "*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	calls := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") && file != "demo_main_test.go" {
			continue
		}
		data, err := fs.ReadFile(dir, file)
		require.NoError(t, err)
		source, err := parser.ParseFile(fset, file, data, parser.SkipObjectResolution)
		require.NoError(t, err)
		for node := range ast.Preorder(source) {
			if call, ok := node.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
					calls[selector.Sel.Name] = true
				}
			}
		}
	}
	return calls
}
