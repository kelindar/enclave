package agent

import (
	"context"
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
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

func TestPeerPermissionRedactionPreservesProtocol(t *testing.T) {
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

func TestSessionUpdateCannotModifyOutput(t *testing.T) {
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

func TestPermissionEventsCannotModifyProtocolOptions(t *testing.T) {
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

func TestPeerPreservesUnmatchedCredentialPrefix(t *testing.T) {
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

func TestPeerRedactsInterleavedTextChunksInOrder(t *testing.T) {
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
