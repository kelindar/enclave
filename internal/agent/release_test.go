package agent

import (
	"context"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestPreflightBeforeProvision(t *testing.T) {
	p := &fixtureProvider{status: func(context.Context) (sandbox.Status, error) {
		t.Fatal("unexpected status lookup")
		return sandbox.Status{}, nil
	}}
	c := reusableClient(t, p, 0)
	opts := sandbox.CreateOptions{RequestID: "new"}
	ref := SessionRef{Sandbox: fixtureRef, SessionID: "native"}
	for _, req := range []Request{
		{Session: &ref, Sandbox: &fixtureRef}, {Create: opts, Session: &ref}, {Create: opts, Sandbox: &fixtureRef},
		{Model: ModelConfig{Name: "missing URL"}}, {Model: ModelConfig{BaseURL: "https://model.example"}},
		{Model: ModelConfig{Name: "m", BaseURL: "invalid"}},
		{Model: ModelConfig{Name: " ", BaseURL: "https://model.example", Auth: EndpointCredential{Delivery: External, Source: tokenSource(func(context.Context) (Token, error) { t.Fatal("resolved token"); return Token{}, nil })}}},
	} {
		req.Input = []acp.ContentBlock{acp.TextBlock("test")}
		_, err := c.Run(t.Context(), req, nil)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		var apiErr *sandbox.Error
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, sandbox.NotDispatched, apiErr.Outcome)
	}
	require.Zero(t, p.created.Load())
	require.Zero(t, p.opened.Load())
}

func TestCallbackCancellation(t *testing.T) {
	for _, when := range []EventType{SessionReady, SessionUpdate} {
		t.Run(string(when), func(t *testing.T) {
			p := &fixtureProvider{block: true}
			c := reusableClient(t, p, 0)
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			var ref SessionRef
			result, err := c.Run(ctx, Request{Input: []acp.ContentBlock{acp.TextBlock("test")}}, func(event Event) error {
				if event.Type == SessionReady {
					ref = *event.Session
					event.Session.SessionID = "changed"
					if e := c.DeleteSandbox(ctx, ref.Sandbox); !isConflict(e) {
						return sandbox.ErrState
					}
					expired, cancel := context.WithCancel(ctx)
					cancel()
					if c.Cancel(expired, ref) == nil {
						return sandbox.ErrState
					}
				}
				if event.Type == when {
					return c.Cancel(ctx, ref)
				}
				return nil
			})
			require.NoError(t, ctx.Err())
			require.Zero(t, p.deleted.Load())
			if when == SessionReady {
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, p.prompts.Load())
			} else {
				require.NoError(t, err)
				require.Equal(t, acp.StopReasonCancelled, result.StopReason)
			}
		})
	}
}

func isConflict(err error) bool {
	e, ok := err.(*sandbox.Error)
	return ok && e.Kind == sandbox.ErrConflict && e.Outcome == sandbox.NotDispatched
}

type deletingProvider struct {
	*headerFixtureProvider
	entered, release chan struct{}
}

func (p *deletingProvider) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	if p.deleted.Add(1) == 1 {
		close(p.entered)
		select {
		case <-p.release:
			return sandbox.ErrTemporary
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestDeleteAdmission(t *testing.T) {
	p := &deletingProvider{&headerFixtureProvider{fixtureProvider: &fixtureProvider{}}, make(chan struct{}), make(chan struct{})}
	c := reusableClient(t, p, 0)
	record := &processRetirement{ref: fixtureRef, required: true, unresolved: true}
	c.processes[record] = struct{}{}
	done := make(chan error, 1)
	go func() { done <- c.DeleteSandbox(t.Context(), fixtureRef) }()
	select {
	case <-p.entered:
	case <-time.After(time.Second):
		t.Fatal("delete not started")
	}
	alias := fixtureRef
	alias.Name = "alternate"
	require.True(t, isConflict(c.DeleteSandbox(t.Context(), alias)))
	req := Request{Sandbox: &alias, Input: []acp.ContentBlock{acp.TextBlock("test")}}
	_, err := c.Run(t.Context(), req, nil)
	require.True(t, isConflict(err))
	alias.ID = "other"
	_, err = c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	close(p.release)
	require.ErrorIs(t, <-done, sandbox.ErrTemporary)
	require.ErrorIs(t, c.checkRetirements(fixtureRef), sandbox.ErrState)
	require.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
	require.NoError(t, c.checkRetirements(fixtureRef))
}

type lostStart struct{ *fixtureProvider }

func (p lostStart) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	return nil, &sandbox.Error{Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
}

func TestNoRetirementWithoutHeaderUpdates(t *testing.T) {
	for _, p := range []Provider{lostStart{&fixtureProvider{}}, &fixtureProvider{disconnect: true}, &immutableFixture{fixtureProvider: &fixtureProvider{disconnect: true}}} {
		c := reusableClient(t, p, 0)
		for _, id := range []string{"one", "two"} {
			ref := fixtureRef
			ref.ID = id
			_, err := c.Run(t.Context(), Request{Sandbox: &ref, Input: []acp.ContentBlock{acp.TextBlock("test")}}, nil)
			require.Error(t, err)
		}
		c.mu.Lock()
		records := len(c.processes)
		c.mu.Unlock()
		require.Zero(t, records)
	}
}

func TestUnconfirmedProcessRecords(t *testing.T) {
	for _, p := range []Provider{lostStart{&fixtureProvider{}}, &fixtureProvider{disconnect: true}} {
		mutable := struct {
			Provider
			sandbox.HeaderUpdater
		}{p, &headerFixtureProvider{}}
		c := reusableClient(t, mutable, 0)
		for range 12 {
			_, err := c.Run(t.Context(), Request{Sandbox: &fixtureRef, Input: []acp.ContentBlock{acp.TextBlock("test")}}, nil)
			require.Error(t, err)
		}
		require.Eventually(t, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			for record := range c.processes {
				return len(c.processes) == 1 && record.unresolved
			}
			return false
		}, time.Second, time.Millisecond)
		require.ErrorIs(t, c.prepareHeaderUpdate(&activeRun{}, fixtureRef, headerKey(map[string]map[string]string{})), sandbox.ErrState)
		require.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
		require.NoError(t, c.checkRetirements(fixtureRef))
	}
}
