package sandbox_test

import (
	"bytes"
	"encoding/json"
	"testing"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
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

func TestValidateCommand(t *testing.T) {
	for name, cmd := range map[string]sandbox.Command{
		"missing": {}, "empty": {Argv: []string{""}}, "argument": {Argv: []string{"echo", "a\x00b"}}, "directory": {Argv: []string{"ls"}, Dir: "\x00"},
		"empty key": {Argv: []string{"env"}, Env: map[string]string{"": "x"}},
		"bad key":   {Argv: []string{"env"}, Env: map[string]string{"k=": "x"}},
		"bad value": {Argv: []string{"env"}, Env: map[string]string{"k": "x\x00"}},
	} {
		t.Run(name, func(t *testing.T) { assert.ErrorIs(t, sandbox.ValidateCommand(cmd), sandbox.ErrInvalid) })
	}
	assert.NoError(t, sandbox.ValidateCommand(sandbox.Command{Argv: []string{"env", ""}, Env: map[string]string{"k": "a=b"}}))
	assert.ErrorIs(t, sandbox.ValidateRef(sandbox.SandboxRef{Provider: "test", ID: " "}, "test"), sandbox.ErrInvalid)
}
