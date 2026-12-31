package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/agent"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type recoveryProvider struct {
	agent.Provider
	ref     sandbox.SandboxRef
	calls   int
	missing bool
}

func (p *recoveryProvider) Create(context.Context, sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	p.calls++
	return sandbox.SandboxRef{}, &sandbox.Error{Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
}
func (p *recoveryProvider) ResolveName(_ context.Context, name string) (sandbox.SandboxRef, error) {
	if p.missing || name == "" {
		return sandbox.SandboxRef{}, sandbox.ErrNotFound
	}
	return p.ref, nil
}
func (p *recoveryProvider) Status(_ context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	if p.missing || ref != p.ref {
		return sandbox.Status{}, sandbox.ErrNotFound
	}
	return sandbox.Status{State: sandbox.Running}, nil
}
func (p *recoveryProvider) ResolveRequest(_ context.Context, id string) (sandbox.SandboxRef, error) {
	if p.missing || id != "fresh" {
		return sandbox.SandboxRef{}, sandbox.ErrUnknown
	}
	return p.ref, nil
}

func TestCreationRecovery(t *testing.T) {
	for _, name := range []string{"sprites", "upstash", "cloudflare", "munito"} {
		t.Run(name, func(t *testing.T) {
			p := &recoveryProvider{ref: sandbox.SandboxRef{Provider: name, ID: "resource"}}
			switch name {
			case "sprites", "upstash":
				p.ref.Name = "fresh"
			case "cloudflare":
				p.ref.ID = "fresh"
			}
			file := filepath.Join(t.TempDir(), "session.json")
			opts := sandbox.CreateOptions{RequestID: "fresh"}
			var state savedState
			_, err := state.trackCreation(file, name, p, nil)(t.Context(), opts, nil)
			require.ErrorIs(t, err, sandbox.ErrUnknown)
			read := func() savedState {
				raw, err := os.ReadFile(file)
				require.NoError(t, err)
				var restored savedState
				require.NoError(t, loadState(raw, &restored))
				return restored
			}
			restored := read()
			require.NotNil(t, restored.Pending)
			p.missing = true
			require.Error(t, restored.recoverCreation(t.Context(), name, p, file))
			restored = read()
			require.NotNil(t, restored.Pending)
			p.missing = false
			require.NoError(t, restored.recoverCreation(t.Context(), name, p, file))
			restored = read()
			require.Nil(t, restored.Pending)
			require.Equal(t, p.ref, restored.Session.Sandbox)
			require.Empty(t, restored.Session.SessionID)
			require.Equal(t, 1, p.calls)
		})
	}
}

func TestJournalBeforeCreate(t *testing.T) {
	p := &recoveryProvider{}
	var state savedState
	opts := sandbox.CreateOptions{RequestID: "fresh"}
	_, err := state.trackCreation(t.TempDir(), "sprites", p, nil)(t.Context(), opts, nil)
	require.Error(t, err)
	require.Zero(t, p.calls)
	file := filepath.Join(t.TempDir(), "session.json")
	state = savedState{}
	create := func(_ context.Context, _ sandbox.CreateOptions, _ map[string]map[string]string) (sandbox.SandboxRef, error) {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Contains(t, string(data), "fresh")
		require.NotContains(t, string(data), "secret")
		return sandbox.SandboxRef{Provider: "upstash", ID: "known"}, nil
	}
	_, err = state.trackCreation(file, "upstash", p, create)(t.Context(), opts, map[string]map[string]string{"example.com": {"Authorization": "secret"}})
	require.NoError(t, err)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Contains(t, string(data), "known")
	require.NotContains(t, string(data), "secret")
	require.NotContains(t, string(data), "Pending")
}

func TestSuccessOnlyCleanup(t *testing.T) {
	file := filepath.Join(t.TempDir(), "chat.json")
	ref := agent.SessionRef{Sandbox: sandbox.SandboxRef{ID: "demo"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, reason := range []acp.StopReason{acp.StopReasonCancelled, acp.StopReasonMaxTokens, acp.StopReasonMaxTurnRequests, acp.StopReasonEndTurn, acp.StopReasonRefusal} {
		state := savedState{Session: ref}
		require.NoError(t, state.record(agent.Result{StopReason: reason}, nil))
		require.NoError(t, state.record(agent.Result{StopReason: acp.StopReasonEndTurn}, nil))
		require.NoError(t, saveState(file, state))
		deleted := false
		remove := func(cleanup context.Context, _ sandbox.SandboxRef) error {
			require.NoError(t, cleanup.Err())
			_, bounded := cleanup.Deadline()
			require.True(t, bounded)
			deleted = true
			return nil
		}
		require.NoError(t, state.cleanup(ctx, agent.SessionRef{}, file, true, remove))
		require.False(t, deleted)
		err := state.cleanup(ctx, ref, file, true, remove)
		if reason == acp.StopReasonRefusal || reason == acp.StopReasonEndTurn {
			require.NoError(t, err)
			require.True(t, deleted)
			require.NoFileExists(t, file)
		} else {
			require.Error(t, err)
			require.False(t, deleted)
			require.FileExists(t, file)
		}
	}
	state := savedState{Session: ref}
	require.NoError(t, saveState(file, state))
	require.ErrorIs(t, state.cleanup(ctx, ref, file, true, func(context.Context, sandbox.SandboxRef) error { return sandbox.ErrTemporary }), sandbox.ErrTemporary)
	require.FileExists(t, file)
	require.Error(t, state.record(agent.Result{StopReason: acp.StopReasonEndTurn}, errors.New("completion handler failed")))
	require.True(t, state.incomplete)
}

func TestLostSnapshotResponse(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	makeClient := func(exchanges ...conformance.Exchange) agent.Provider {
		http.DefaultTransport = conformance.HTTP(t, nil, exchanges...)
		binding, err := sandbox.Bind(upstash.New("fixture"))
		require.NoError(t, err)
		return sandbox.ProviderOf(binding)
	}
	p := makeClient(conformance.Exchange{Request: "POST /v2/box/from-snapshot", JSON: `{"snapshot_id":"seed","name":"fresh"}`, Err: io.ErrUnexpectedEOF})
	file := filepath.Join(t.TempDir(), "journal")
	var state savedState
	restore := func(ctx context.Context, o sandbox.CreateOptions, h map[string]map[string]string) (sandbox.SandboxRef, error) {
		return sandbox.Create(ctx, upstash.New("fixture", upstash.WithSnapshot("seed"), upstash.WithHeaders(h)), o.RequestID)
	}
	client, err := agent.New(p, agent.Config{Cwd: "/tmp", Launch: agent.EinoLaunch(sandbox.Command{Argv: []string{"worker"}}), Provision: state.trackCreation(file, "upstash", p, restore)})
	require.NoError(t, err)
	defer client.Close()
	result, err := client.Run(t.Context(), agent.Request{Create: sandbox.CreateOptions{RequestID: "fresh"}, TurnID: "unstarted", Input: []acp.ContentBlock{acp.TextBlock("never sent")}}, nil)
	require.ErrorIs(t, err, sandbox.ErrUnknown)
	require.Empty(t, result.Session)
	require.Equal(t, "unstarted", result.TurnID)
	const get = "GET /v2/box/fresh"
	fresh := makeClient(conformance.Exchange{Request: get, Status: 404}, conformance.Exchange{Request: get, Err: io.ErrUnexpectedEOF}, conformance.Exchange{Request: get, Response: `{"id":"another","name":"wrong"}`}, conformance.Exchange{Request: get, Response: `{"id":"box_1","name":"fresh","status":"idle"}`}, conformance.Exchange{Request: "DELETE /v2/box/box_1", Err: io.ErrUnexpectedEOF})
	read := func() savedState {
		b, err := os.ReadFile(file)
		require.NoError(t, err)
		var s savedState
		require.NoError(t, loadState(b, &s))
		return s
	}
	for range 3 {
		s := read()
		require.NotNil(t, s.Pending)
		require.Error(t, s.recoverCreation(t.Context(), "upstash", fresh, file))
	}
	s := read()
	require.NoError(t, s.recoverCreation(t.Context(), "upstash", fresh, file))
	require.Equal(t, sandbox.SandboxRef{Provider: "upstash", ID: "box_1", Name: "fresh"}, s.Session.Sandbox)
	require.Empty(t, s.Session.SessionID)
	require.Error(t, fresh.Delete(t.Context(), s.Session.Sandbox))
	require.Equal(t, s.Session, read().Session)
}

type headerProvider struct{ agent.Provider }

func (headerProvider) CreateWithHeaders(ctx context.Context, _ sandbox.CreateOptions, _ map[string]map[string]string) (sandbox.SandboxRef, error) {
	return sandbox.SandboxRef{ID: "created"}, ctx.Err()
}
func TestJournalOutcomes(t *testing.T) {
	opts := sandbox.CreateOptions{RequestID: "request"}
	headers := map[string]map[string]string{"example.org": {"Foo": "bar"}}
	for _, outcome := range []sandbox.Outcome{sandbox.Confirmed, sandbox.NotDispatched, sandbox.Rejected, sandbox.Unknown, ""} {
		t.Run(string(outcome), func(t *testing.T) {
			var s savedState
			create := s.trackCreation("", fixtureSprites, nil, func(context.Context, sandbox.CreateOptions, map[string]map[string]string) (sandbox.SandboxRef, error) {
				ref := sandbox.SandboxRef{ID: "created"}
				if outcome == "" {
					return ref, io.ErrUnexpectedEOF
				}
				return ref, &sandbox.Error{Outcome: outcome, Kind: sandbox.ErrTemporary}
			})
			_, err := create(t.Context(), opts, nil)
			require.Error(t, err)
			require.Equal(t, outcome == sandbox.Confirmed, s.Session.Sandbox.ID != "")
			require.Equal(t, outcome == sandbox.Unknown || outcome == "", s.Pending != nil)
		})
	}
	var s savedState
	_, err := s.trackCreation("", fixtureSprites, nil, nil)(t.Context(), opts, headers)
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
	require.Nil(t, s.Pending)
	_, err = s.trackCreation("", fixtureSprites, headerProvider{}, nil)(t.Context(), opts, headers)
	require.NoError(t, err)
	require.Equal(t, "created", s.Session.Sandbox.ID)
}

func TestJournalGuards(t *testing.T) {
	for _, s := range []savedState{{}, {Pending: &pendingCreation{}}, {Session: agent.SessionRef{Sandbox: sandbox.SandboxRef{ID: "saved"}}}} {
		opts := sandbox.CreateOptions{}
		if s.Pending != nil || s.Session.Sandbox.ID != "" {
			opts.RequestID = "new"
		}
		_, err := s.trackCreation("", fixtureSprites, nil, nil)(t.Context(), opts, nil)
		require.ErrorContains(t, err, "fresh recovery")
	}
	for _, name := range []string{fixtureSprites, "munito"} {
		s := savedState{Pending: &pendingCreation{Provider: name}}
		require.ErrorContains(t, s.recoverCreation(t.Context(), name, nil, ""), "check pending")
		s.Pending.RequestID = "request"
		require.ErrorIs(t, s.recoverCreation(t.Context(), name, nil, ""), sandbox.ErrUnsupported)
		s.Session.Sandbox.ID = savedID
		require.ErrorContains(t, s.recoverCreation(t.Context(), name, nil, ""), "check pending")
	}
}

func TestStaleCreation(t *testing.T) {
	s := savedState{Pending: &pendingCreation{fixtureSprites, "original"}}
	p := &recoveryProvider{ref: sandbox.SandboxRef{Provider: fixtureSprites, ID: "another", Name: "replacement"}}
	require.ErrorIs(t, s.recoverCreation(t.Context(), fixtureSprites, p, ""), sandbox.ErrStale)
	require.NotNil(t, s.Pending)
}
