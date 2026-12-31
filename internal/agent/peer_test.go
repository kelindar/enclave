package agent

import (
	"context"
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPeerPermissions(t *testing.T) {
	request := acp.RequestPermissionRequest{SessionId: "session", Options: []acp.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}, {OptionId: "deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce}}}
	for _, choice := range []string{"", "allow", "unknown"} {
		t.Run(choice, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var events []EventType
			p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, emit: func(event Event) error { events = append(events, event.Type); return nil }}
			if choice != "" {
				p.permission = func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
					return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: acp.PermissionOptionId(choice)}}}, nil
				}
			}
			response, err := p.RequestPermission(ctx, request)
			require.NoError(t, err)
			want := "deny"
			if choice == "allow" {
				want = "allow"
			}
			require.Equal(t, want, string(response.Outcome.Selected.OptionId))
			require.Equal(t, []EventType{PermissionRequested, PermissionResolved}, events)
		})
	}
}

func TestPermissionRedaction(t *testing.T) {
	const secret = "dummy-secret"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := acp.RequestPermissionRequest{SessionId: "session", Options: []acp.PermissionOption{{OptionId: "allow", Name: secret, Kind: acp.PermissionOptionKindAllowOnce}}, Meta: acp.Meta{secret: json.RawMessage(`"hidden"`), "value": json.RawMessage(`"dummy-secret"`)}}
	p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, secrets: []string{secret}, emit: func(event Event) error {
		data, err := json.Marshal(event)
		require.NoError(t, err)
		require.NotContains(t, string(data), secret)
		return nil
	}, permission: func(_ context.Context, visible acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		require.Equal(t, "[redacted]", visible.Options[0].Name)
		return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: "allow"}}, Meta: acp.Meta{"value": json.RawMessage(`"dummy-secret"`)}}, nil
	}}
	response, err := p.RequestPermission(ctx, request)
	require.NoError(t, err)
	require.Equal(t, acp.PermissionOptionId("allow"), response.Outcome.Selected.OptionId)
	require.Equal(t, secret, request.Options[0].Name)
	require.Contains(t, request.Meta, secret)
	require.Contains(t, string(response.Meta["value"]), secret)

	request.Options[0].OptionId = secret
	response, err = p.RequestPermission(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, response.Outcome.Cancelled)
	require.Equal(t, acp.PermissionOptionId(secret), request.Options[0].OptionId)
	_, err = p.finish()
	require.Error(t, err)
}

func TestPeerSanitizeFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, secrets: []string{"dummy-secret"}, emit: func(Event) error {
		t.Fatal("invalid event must not be emitted")
		return nil
	}}
	update := acp.SessionNotification{SessionId: "session", Update: acp.UpdateAgentMessageText("dummy-secret"), Meta: acp.Meta{"invalid": json.RawMessage(`{`)}}
	require.Error(t, p.SessionUpdate(ctx, update))
	output, err := p.finish()
	require.Error(t, err)
	require.Empty(t, output)
}

func TestOutputIsolation(t *testing.T) {
	c := reusableClient(t, newEinoFixtureProvider(true), 0)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("current")}}
	result, err := c.Run(t.Context(), req, func(e Event) error {
		if e.Type == SessionUpdate && e.Update.Update.AgentMessageChunk != nil {
			e.Update.Update.AgentMessageChunk.Content.Text.Text = "observer edit"
		}
		return nil
	})
	require.NoError(t, err)
	require.Len(t, result.Output, 1)
	require.Len(t, result.Messages, 2)
	require.Equal(t, "ok", result.Messages[1].Content)
	require.Equal(t, result.Messages[1].Content, result.Output[0].Text.Text)
}

func TestPermissionOptionIsolation(t *testing.T) {
	for _, replacement := range []acp.PermissionOptionId{"unexpected", "allow"} {
		t.Run(string(replacement), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := acp.RequestPermissionRequest{SessionId: "session", Options: []acp.PermissionOption{
				{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "deny", Name: "Deny", Kind: acp.PermissionOptionKindRejectOnce},
			}}
			var seen acp.PermissionOptionId
			p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, emit: func(event Event) error {
				switch event.Type {
				case PermissionRequested:
					event.Permission.Options[1].OptionId = replacement
				case PermissionResolved:
					event.Decision.Outcome.Selected.OptionId = "unexpected"
				}
				return nil
			}, permission: func(_ context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				seen = req.Options[1].OptionId
				return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: seen}}}, nil
			}}
			response, err := p.RequestPermission(ctx, request)
			require.NoError(t, err)
			require.Equal(t, acp.PermissionOptionId("deny"), response.Outcome.Selected.OptionId)
			require.Equal(t, acp.PermissionOptionId("deny"), seen)
			require.Equal(t, acp.PermissionOptionId("deny"), request.Options[1].OptionId)
		})
	}
}

func TestPermissionCancellationOrder(t *testing.T) {
	for _, when := range []string{"before", "requested", "handler", "resolved", "request context"} {
		t.Run(when, func(t *testing.T) {
			turn, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if when == "before" {
				cancel()
			}
			if when == "request context" {
				stop()
			}
			req := acp.RequestPermissionRequest{SessionId: "session", Options: []acp.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}}}
			called, resolved := false, 0
			p := &peer{sessionID: "session", turnCtx: turn, cancel: cancel, emit: func(e Event) error {
				if e.Type == PermissionRequested && when == "requested" {
					cancel()
				}
				if e.Type == PermissionResolved {
					resolved++
					require.Equal(t, when == "resolved", e.Decision.Outcome.Selected != nil)
					if when == "resolved" {
						cancel()
					}
				}
				return nil
			}, permission: func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				called = true
				if when == "handler" {
					cancel()
				}
				return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: "allow"}}}, nil
			}}
			got, err := p.RequestPermission(ctx, req)
			require.NoError(t, err)
			require.Equal(t, when == "handler" || when == "resolved", called)
			require.Equal(t, 1, resolved)
			if when == "resolved" {
				require.ErrorIs(t, turn.Err(), context.Canceled)
				require.Equal(t, acp.PermissionOptionId("allow"), got.Outcome.Selected.OptionId)
			} else {
				require.NotNil(t, got.Outcome.Cancelled)
			}
		})
	}
}

func TestUnmatchedTokenPrefix(t *testing.T) {
	for _, transition := range []string{"thought", "permission"} {
		t.Run(transition, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var emitted string
			p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, secrets: []string{"dummy-secret"}, emit: func(event Event) error {
				if event.Update != nil {
					if chunk := event.Update.Update.AgentMessageChunk; chunk != nil {
						emitted += chunk.Content.Text.Text
					}
				}
				return nil
			}}
			require.NoError(t, p.SessionUpdate(ctx, acp.SessionNotification{SessionId: "session", Update: acp.UpdateAgentMessageText("world")}))
			if transition == "thought" {
				require.NoError(t, p.SessionUpdate(ctx, acp.SessionNotification{SessionId: "session", Update: acp.UpdateAgentThoughtText("reasoning")}))
			} else {
				_, err := p.RequestPermission(ctx, acp.RequestPermissionRequest{SessionId: "session", Options: []acp.PermissionOption{}})
				require.NoError(t, err)
			}
			if transition == "permission" {
				require.Equal(t, "world", emitted, "pending text must be emitted before permission")
			}
			output, err := p.finish()
			require.NoError(t, err)
			var combined string
			for _, part := range output {
				combined += part.Text.Text
			}
			require.Equal(t, "world", combined)
			require.Equal(t, "world", emitted)
		})
	}
}

func TestInterleavedRedaction(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var events []string
	p := &peer{sessionID: "session", turnCtx: ctx, cancel: cancel, secrets: []string{`dummy-secret"`}, emit: func(event Event) error {
		if chunk := event.Update.Update.AgentMessageChunk; chunk != nil {
			events = append(events, "message:"+chunk.Content.Text.Text)
		}
		if chunk := event.Update.Update.AgentThoughtChunk; chunk != nil {
			events = append(events, "thought:"+chunk.Content.Text.Text)
		}
		return nil
	}}
	for _, update := range []acp.SessionUpdate{
		acp.UpdateAgentMessageText("before dum"),
		acp.UpdateAgentThoughtText("thinking"),
		acp.UpdateAgentMessageText("my-"),
		acp.UpdateAgentThoughtText(" again"),
		acp.UpdateAgentMessageText(`secret" after`),
	} {
		require.NoError(t, p.SessionUpdate(ctx, acp.SessionNotification{SessionId: "session", Update: update}))
	}
	output, err := p.finish()
	require.NoError(t, err)
	var text string
	for _, part := range output {
		text += part.Text.Text
	}
	require.Equal(t, "before [redacted] after", text)
	require.Equal(t, []string{"message:before ", "message:[redacted]", "thought:thinking", "message:", "thought: again", "message: after"}, events)
}

func activePeer(t *testing.T) *peer {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &peer{turnCtx: ctx, cancel: cancel, sessionID: nativeSession}
}

func TestRequestRouting(t *testing.T) {
	for name, id := range map[string]string{"inactive": "", "mismatched session": "another"} {
		t.Run(name, func(t *testing.T) {
			p := activePeer(t)
			p.sessionID = id
			p.emit = func(Event) error { t.Fatal("unexpected callback"); return nil }
			update := acp.SessionNotification{SessionId: nativeSession, Update: acp.UpdateAgentMessageText("text")}
			assert.NoError(t, p.SessionUpdate(t.Context(), update))
			response, err := p.RequestPermission(t.Context(), acp.RequestPermissionRequest{SessionId: nativeSession})
			assert.NoError(t, err)
			assert.NotNil(t, response.Outcome.Cancelled)
			assert.Empty(t, p.output)
		})
	}
}

func TestToolUpdates(t *testing.T) {
	p := activePeer(t)
	tool := ToolEvent{ID: "call", Name: lookupTool, Status: "completed"}
	meta, err := acp.NewMeta(map[string]any{einowire.ToolKey: tool})
	require.NoError(t, err)
	var observed *ToolEvent
	p.emit = func(e Event) error { observed = e.Tool; return nil }
	update := acp.SessionNotification{SessionId: nativeSession, Update: acp.UpdateToolCall("call"), Meta: meta}
	require.NoError(t, p.SessionUpdate(t.Context(), update))
	assert.Equal(t, &tool, observed)
	update.Meta[einowire.ToolKey] = json.RawMessage("false")
	err = p.SessionUpdate(t.Context(), update)
	require.Error(t, err)
	assert.ErrorIs(t, p.SessionUpdate(t.Context(), update), err)
	assert.ErrorIs(t, p.fail(sandbox.ErrState), err)
	assert.ErrorIs(t, p.turnCtx.Err(), context.Canceled)
}

func TestRedactionBoundary(t *testing.T) {
	const token = "secret"
	for name, chunks := range map[string][]string{
		"middle": {"left ", "se", "cr", "et right"},
		"shared": {"left s", "ec", "ret right"},
		"whole":  {"left ", token, " right"},
	} {
		t.Run(name, func(t *testing.T) {
			var parts []*acp.ContentBlockText
			for _, chunk := range chunks {
				parts = append(parts, &acp.ContentBlockText{Text: chunk})
			}
			assert.False(t, redactChunks(parts, []string{token}))
			assert.Equal(t, "left [redacted] right", joinedText(parts))
		})
	}
	_, err := redactJSON([]byte("{"), []string{token})
	assert.Error(t, err)
}

func TestPendingThoughts(t *testing.T) {
	p := activePeer(t)
	p.secrets = []string{"credential"}
	count := 0
	p.emit = func(Event) error { count++; return nil }
	update := acp.SessionNotification{SessionId: nativeSession, Update: acp.UpdateAgentThoughtText("before cre")}
	require.NoError(t, p.SessionUpdate(t.Context(), update))
	update.Update = acp.UpdatePlan()
	for range 30 {
		require.NoError(t, p.SessionUpdate(t.Context(), update))
	}
	assert.Equal(t, 1, count)
	require.NoError(t, p.SessionUpdate(t.Context(), update))
	assert.Equal(t, 33, count)
	assert.Empty(t, p.pending)
}

func TestInvalidPermission(t *testing.T) {
	malformed := acp.Meta{"invalid": json.RawMessage("{")}
	for name, tc := range map[string]struct {
		secrets []string
		meta    acp.Meta
	}{
		"removed options":  {secrets: []string{"options"}},
		"invalid metadata": {meta: malformed},
	} {
		t.Run(name, func(t *testing.T) {
			p := activePeer(t)
			p.secrets = tc.secrets
			req := acp.RequestPermissionRequest{SessionId: nativeSession, Meta: tc.meta, Options: []acp.PermissionOption{{OptionId: "approve"}}}
			response, err := p.RequestPermission(t.Context(), req)
			assert.NoError(t, err)
			assert.NotNil(t, response.Outcome.Cancelled)
			assert.ErrorIs(t, p.err, sandbox.ErrState)
		})
	}
	p := activePeer(t)
	p.emit = func(Event) error { return nil }
	p.permission = func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		return cancelledPermission(), nil
	}
	assert.ErrorIs(t, p.emitPermission(acp.RequestPermissionRequest{Meta: malformed}), sandbox.ErrState)
}

func TestObserverErrors(t *testing.T) {
	for name, kind := range map[string]EventType{"pending": SessionUpdate, "resolved": PermissionResolved} {
		t.Run(name, func(t *testing.T) {
			p := activePeer(t)
			p.secrets = []string{"credential"}
			p.emit = func(e Event) error {
				if e.Type == kind {
					return sandbox.ErrConflict
				}
				return nil
			}
			p.pending = []acp.SessionNotification{{SessionId: nativeSession, Update: acp.UpdateAgentMessageText("cre")}}
			response, err := p.RequestPermission(t.Context(), acp.RequestPermissionRequest{SessionId: nativeSession})
			assert.NoError(t, err)
			assert.NotNil(t, response.Outcome.Cancelled)
			assert.ErrorIs(t, p.err, sandbox.ErrConflict)
		})
	}
	p := activePeer(t)
	p.emit = func(Event) error { return nil }
	bad := acp.UpdateAgentMessageText("text")
	bad.AgentMessageChunk.Content.Text.Meta = acp.Meta{"bad": json.RawMessage("{")}
	err := p.SessionUpdate(t.Context(), acp.SessionNotification{SessionId: nativeSession, Update: bad})
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.Empty(t, p.output)
}

func TestPermissionOutcome(t *testing.T) {
	for _, name := range []string{"handler error", "invalid outcome", "cancelled decision", "cancelled request", "turn ended", "turn failed", "bad metadata"} {
		t.Run(name, func(t *testing.T) {
			p := activePeer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := acp.RequestPermissionRequest{SessionId: nativeSession, Options: []acp.PermissionOption{{Kind: acp.PermissionOptionKindRejectOnce, OptionId: "reject"}}}
			p.permission = func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				decision := cancelledPermission()
				switch name {
				case "handler error":
					return decision, sandbox.ErrState
				case "invalid outcome":
					return acp.RequestPermissionResponse{}, nil
				case "cancelled request":
					cancel()
				case "turn ended":
					_, err := p.finish()
					assert.NoError(t, err)
				case "turn failed":
					assert.ErrorIs(t, p.fail(sandbox.ErrAuth), sandbox.ErrAuth)
				case "bad metadata":
					decision.Meta = acp.Meta{"malformed": json.RawMessage("{")}
				}
				return decision, nil
			}
			response, err := p.RequestPermission(ctx, req)
			require.NoError(t, err)
			if name == "cancelled decision" {
				assert.NotNil(t, response.Outcome.Cancelled)
				return
			}
			require.NotNil(t, response.Outcome.Selected)
			assert.Equal(t, req.Options[0].OptionId, response.Outcome.Selected.OptionId)
		})
	}
}
