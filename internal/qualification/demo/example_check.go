package demo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CheckExamples checks the native client against the driver's own recipes and shared lifecycle walkthrough.
func CheckExamples(t *testing.T, client any) {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	require.True(t, ok)
	shared := exampleCalls(t, filepath.Dir(source))
	calls := exampleCalls(t, ".")
	typ := reflect.TypeOf(client)
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		assert.True(t, calls[name] || shared[name], "missing example for %s.%s", typ, name)
	}
}

func exampleCalls(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	calls := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") && filepath.Base(file) != "demo_main_test.go" {
			continue
		}
		source, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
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
