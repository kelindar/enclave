package demo

import (
	"context"
	"testing"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type unsupportedProcess struct {
	*exampleSandbox
	state sandbox.State
	err   error
}

func (p unsupportedProcess) Status(context.Context, sandbox.SandboxRef) (sandbox.Status, error) {
	return sandbox.Status{State: p.state}, p.err
}
func (p unsupportedProcess) ResumeSandbox(context.Context, sandbox.SandboxRef) error { return p.err }
func (p unsupportedProcess) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	if p.fail == "process" {
		return nil, sandbox.ErrAuth
	}
	return nil, sandbox.ErrUnsupported
}

func TestProvisioning(t *testing.T) {
	for name, tc := range map[string]struct {
		state sandbox.State
		err   error
		want  string
	}{
		"failed":  {sandbox.Failed, nil, "provisioning failed"},
		"pending": {sandbox.Pending, nil, "context canceled"},
		"missing": {sandbox.UnknownState, sandbox.ErrNotFound, "check sandbox status"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			p := unsupportedProcess{new(exampleSandbox), tc.state, tc.err}
			_, err := WaitForProvisioning(ctx, p, sandbox.SandboxRef{})
			assert.ErrorContains(t, err, tc.want)
			assert.ErrorContains(t, Run(p, "", func(context.Context) (sandbox.SandboxRef, error) { return sandbox.SandboxRef{}, sandbox.ErrAuth }), "create sandbox")
		})
	}
}
func TestDemoProcess(t *testing.T) {
	p := unsupportedProcess{exampleSandbox: new(exampleSandbox), state: sandbox.Running}
	ref := sandbox.SandboxRef{ID: "one"}
	Resume(t.Context(), p, ref)
	require.NoError(t, Run(p, "", nil))
	assert.ErrorContains(t, CheckFileContents(t.Context(), p, ref, "path", "different"), "differ")
	p.fail = "process"
	assert.ErrorIs(t, Run(p, "", nil), sandbox.ErrAuth)
	p.err = sandbox.ErrAuth
	assert.ErrorContains(t, Run(p, "", nil), "check sandbox status")
	assert.PanicsWithValue(t, sandbox.ErrAuth, func() { Resume(t.Context(), p, ref) })
	assert.Equal(t, "ok", Must("ok", nil))
}
