package agent_test

import (
	"context"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type fixture struct {
	driver.Driver
}

func (fixture) Status(context.Context, enclave.Ref) (enclave.Status, error) {
	return enclave.Status{State: "running"}, nil
}

func TestOpen(t *testing.T) {
	ref := enclave.Ref{Provider: "test", ID: "box"}
	box, err := enclave.Open(t.Context(), driver.Configure(fixture{}, nil, nil), ref)
	require.NoError(t, err)
	s, err := agent.New(box, agent.Config{})
	require.NoError(t, err)
	require.Equal(t, ref, s.Ref().Sandbox)
	require.NoError(t, s.Close())
	_, err = agent.Open(box, s.Ref(), agent.Config{})
	require.Equal(t, "invalid", err.(*enclave.Error).Category())
	saved := agent.Ref{Sandbox: ref, SessionID: "chat"}
	resumed, err := agent.Open(box, saved, agent.Config{})
	require.NoError(t, err)
	defer resumed.Close()
	_, err = resumed.Run(t.Context(), "without history", nil)
	require.Equal(t, "invalid", err.(*enclave.Error).Category())
	saved.Sandbox.ID = "other"
	_, err = agent.Open(box, saved, agent.Config{})
	require.Equal(t, "invalid", err.(*enclave.Error).Category())
}
