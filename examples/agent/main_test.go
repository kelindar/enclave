package main

import (
	"context"
	"testing"

	"github.com/kelindar/enclave/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type offline struct{ sandbox.Driver }

func (offline) Status(context.Context, sandbox.SandboxRef) (sandbox.Status, error) {
	return sandbox.Status{State: sandbox.Running}, nil
}
func (offline) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	return nil, sandbox.ErrUnsupported
}
func TestPrompt(t *testing.T) {
	const prompt = "prompt"
	p := sandbox.Configure(offline{}, nil, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "provide a JSON"},
		{[]string{"bad", prompt}, "invalid character"},
		{[]string{"{}", prompt}, "invalid sandbox request"},
		{[]string{`{"Provider":"sprites","ID":"saved"}`, prompt}, "unsupported"},
	} {
		require.ErrorContains(t, run(p, tc.args), tc.want)
	}
	require.NoError(t, printSession(agent.Event{}))
	require.NoError(t, printSession(agent.Event{Type: agent.SessionReady, Session: &agent.Ref{SessionID: "saved"}}))
}
