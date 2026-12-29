package sandbox_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/cloudflare"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/munito"
	"github.com/kelindar/enclave/internal/sprites"
	"github.com/kelindar/enclave/internal/upstash"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReference(t *testing.T) {
	ref := sandbox.SandboxRef{Provider: "fly", ID: "serial", Name: "enclave-4"}
	raw, err := json.Marshal(ref)
	require.NoError(t, err)
	var decoded sandbox.SandboxRef
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, ref, decoded)
	assert.NoError(t, sandbox.ValidateRef(decoded, "fly"))
	assert.ErrorIs(t, sandbox.ValidateRef(decoded, "upstash"), sandbox.ErrInvalid)
	assert.JSONEq(t, `{"provider":"fly","id":"serial","name":"enclave-4"}`, string(raw))

	var legacy sandbox.SandboxRef
	require.NoError(t, json.Unmarshal([]byte(`{"provider":"fly","connection":"dev","id":"serial","name":"enclave-4"}`), &legacy))
	assert.Equal(t, ref, legacy)
}

func TestCapture(t *testing.T) {
	var capture execwire.Capture
	chunk := bytes.Repeat([]byte{0xfe}, 1<<20)
	n, err := capture.Write(chunk)
	require.NoError(t, err)
	assert.Equal(t, len(chunk), n)
	assert.False(t, capture.Truncated())
	n, err = capture.Write([]byte("overflow"))
	require.NoError(t, err)
	assert.Equal(t, 8, n)
	assert.True(t, capture.Truncated())
	assert.Equal(t, chunk, capture.Bytes())
}

func TestProviderExamples(t *testing.T) {
	shared := exampleCalls(t, "../qualification/internal/demo")
	for _, client := range []any{(*cloudflare.Client)(nil), (*munito.Client)(nil), (*sprites.Client)(nil), (*upstash.Client)(nil)} {
		typ := reflect.TypeOf(client)
		_, provider := filepath.Split(typ.Elem().PkgPath())
		t.Run(provider, func(t *testing.T) {
			calls := exampleCalls(t, filepath.Join("../qualification", provider))
			for i := range typ.NumMethod() {
				name := typ.Method(i).Name
				assert.True(t, calls[name] || shared[name], "missing example for %s.%s", provider, name)
			}
		})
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
