package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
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
	s, err := agent.Create(box)
	require.NoError(t, err)
	assert.Equal(t, ref, s.Ref().Sandbox)
	require.NoError(t, s.Close())

	saved := agent.Ref{Sandbox: ref, SessionID: "chat"}
	resumed, err := agent.Open(box, saved)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, resumed.Close()) })
	_, err = resumed.Run(t.Context(), "without history")
	assert.ErrorIs(t, err, driver.ErrInvalid)

	for name, tc := range map[string]struct {
		box *enclave.Sandbox
		ref agent.Ref
	}{
		"absent sandbox":   {nil, saved},
		"empty sandbox":    {&enclave.Sandbox{}, saved},
		"no saved sandbox": {box, agent.Ref{SessionID: saved.SessionID}},
		"no session":       {box, s.Ref()},
		"other sandbox":    {box, agent.Ref{Sandbox: enclave.Ref{Provider: "test", ID: "other"}, SessionID: saved.SessionID}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := agent.Open(tc.box, tc.ref, nil)
			assert.ErrorIs(t, err, driver.ErrInvalid)
			assert.ErrorContains(t, err, "bind agent session")
		})
	}
}

func TestWorkerOptions(t *testing.T) {
	box, err := enclave.Open(t.Context(), driver.Configure(fixture{}, nil, nil), enclave.Ref{ID: "box"})
	require.NoError(t, err)
	configured, err := agent.Create(box, agent.WithModel("custom"), agent.WithSettings(agent.Settings{ModelURL: "https://example.org"}))
	require.NoError(t, err)
	assert.NoError(t, configured.Close())
	for name, opt := range map[string]agent.Option{
		"no worker":              agent.WithWorker(),
		"relative directory":     agent.WithDir("."),
		"negative idle timeout":  agent.WithSettings(agent.Settings{IdleTimeout: -time.Second}),
		"negative token minimum": agent.WithSettings(agent.Settings{MinimumTokenValidity: -time.Second}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := agent.Create(box, opt)
			assert.ErrorIs(t, err, driver.ErrInvalid)
		})
	}
}

func TestEventHandlers(t *testing.T) {
	box, err := enclave.Open(t.Context(), driver.Configure(fixture{}, nil, nil), enclave.Ref{ID: "box"})
	require.NoError(t, err)
	s, err := agent.Create(box, agent.WithACP("worker"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, s.Close()) })
	var calls []int
	handler := func(n int, err error) func(agent.Event) error {
		return func(e agent.Event) error {
			assert.NotNil(t, e.Error)
			calls = append(calls, n)
			return err
		}
	}
	_, err = s.Turn(t.Context(), agent.Turn{}, nil, handler(1, nil), handler(2, driver.ErrState), handler(3, nil))
	assert.ErrorIs(t, err, driver.ErrInvalid)
	assert.Equal(t, []int{1, 2}, calls)
}
