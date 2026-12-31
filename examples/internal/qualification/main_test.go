package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

// TestAgentDemo checks the multi-prompt demo through the SDK client contract.
// The agent tests cover ACP transport and process lifecycle.
func TestAgentDemo(t *testing.T) {
	client := &demoClient{t: t, cancelled: make(chan agent.SessionRef, 1)}
	credential := func(value string, delivery agent.Delivery) agent.EndpointCredential {
		return agent.EndpointCredential{Delivery: delivery, Source: fixedSource{agent.Token{Value: value, ExpiresAt: time.Now().Add(time.Hour)}}}
	}
	request := func(prompt, value string) agent.Request {
		outbound := credential("outbound-"+value, agent.External)
		outbound.URL = "https://gateway.example"
		return agent.Request{Create: sandbox.CreateOptions{RequestID: "fresh"}, Input: []acp.ContentBlock{acp.TextBlock(prompt)}, Model: agent.ModelConfig{Name: "fixture", BaseURL: "https://model.example", Auth: credential("model-"+value, agent.Internal)}, MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "fixture", Type: "http", Url: "https://mcp.example"}}, Auth: credential("mcp-"+value, agent.Internal)}}, Outbound: []agent.EndpointCredential{outbound}}
	}
	file := filepath.Join(t.TempDir(), "session.json")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ref, err := runPrompts(ctx, client, &savedState{}, []agent.Request{request("first", "one"), request("second", "one"), request("rotate", "two"), request("cancel", "two")}, file, 100*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, 4, client.turns)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var saved savedState
	require.NoError(t, loadState(data, &saved))
	require.Equal(t, ref, saved.Session)
	require.Len(t, saved.History, 6)
	require.NoError(t, agent.ValidateHistory(saved.History))
	require.Len(t, saved.Interrupted, 1)
	require.Equal(t, acp.StopReasonCancelled, saved.Interrupted[0].StopReason)
	require.Equal(t, interruptedMessages(), saved.Interrupted[0].Messages)
	require.NotContains(t, string(data), "model-two")

	// A new invocation reads the same session file and must dispatch a valid history.
	next, err := runPrompts(ctx, client, &saved, []agent.Request{request("continue", "two")}, file, 0)
	require.NoError(t, err)
	require.Equal(t, ref, next)
	require.Equal(t, 5, client.turns)
	data, err = os.ReadFile(file)
	require.NoError(t, err)
	var continued savedState
	require.NoError(t, loadState(data, &continued))
	require.Len(t, continued.History, 8)
	require.Equal(t, "continue", messageText(t, continued.History[7]))
	require.NoError(t, agent.ValidateHistory(continued.History))
	require.Equal(t, saved.Interrupted, continued.Interrupted)
}

// The SDK's wire and process lifecycle are covered in agent tests. This fixture
// verifies the demo's history ownership, session persistence and cancellation.
type demoClient struct {
	t         *testing.T
	turns     int
	completed int
	cancelled chan agent.SessionRef
}

func (c *demoClient) Run(ctx context.Context, req agent.Request, emit agent.EventHandler) (agent.Result, error) {
	t := c.t
	t.Helper()
	ref := agent.SessionRef{Sandbox: sandbox.SandboxRef{Provider: "fixture", ID: "demo"}, SessionID: "session"}
	require.Len(t, req.History, c.completed*2)
	require.NoError(t, agent.ValidateHistory(req.History))
	if c.turns != 0 {
		require.Empty(t, req.Create)
		require.Equal(t, &ref, req.Session)
	}
	generation := "one"
	if c.turns >= 2 {
		generation = "two"
	}
	for _, credential := range []struct {
		source agent.CredentialSource
		want   string
	}{
		{req.Model.Auth.Source, "model-" + generation},
		{req.MCPServers[0].Auth.Source, "mcp-" + generation},
		{req.Outbound[0].Source, "outbound-" + generation},
	} {
		token, err := credential.source.Token(ctx)
		require.NoError(t, err)
		require.Equal(t, credential.want, token.Value)
	}
	c.turns++
	require.NoError(t, emit(agent.Event{Type: agent.SessionReady, Session: &ref}))
	prompt := req.Input[0].Text.Text
	if prompt == "cancel" {
		select {
		case got := <-c.cancelled:
			require.Equal(t, ref, got)
		case <-ctx.Done():
			t.Fatal("demo did not cancel the last turn")
		}
		return agent.Result{Session: ref, StopReason: acp.StopReasonCancelled, Messages: interruptedMessages()}, nil
	}
	c.completed++
	return agent.Result{Session: ref, StopReason: acp.StopReasonEndTurn, Messages: []json.RawMessage{textMessage("user", prompt), textMessage("assistant", prompt)}}, nil
}

func (c *demoClient) Cancel(_ context.Context, ref agent.SessionRef) error {
	c.cancelled <- ref
	return nil
}

func interruptedMessages() []json.RawMessage {
	return []json.RawMessage{textMessage("user", "cancel"), json.RawMessage(`{"role":"assistant","tool_calls":[{"id":"pending-call","type":"function","function":{"name":"lookup","arguments":"{}"}}]}`)}
}

func TestReconcileHistory(t *testing.T) {
	previous := []json.RawMessage{textMessage("user", "first"), textMessage("assistant", "answer")}
	partial := interruptedMessages()
	state := savedState{History: append(previous, partial...)}
	require.NoError(t, state.reconcileHistory())
	require.Equal(t, previous, state.History)
	require.Len(t, state.Interrupted, 1)
	require.Equal(t, partial, state.Interrupted[0].Messages)
	// Reusing the history's backing array must not overwrite the archived turn.
	require.NoError(t, state.record(agent.Result{StopReason: acp.StopReasonEndTurn, Messages: []json.RawMessage{textMessage("user", "next"), textMessage("assistant", "next answer")}}, nil))
	require.Equal(t, partial, state.Interrupted[0].Messages)
	require.NoError(t, agent.ValidateHistory(state.History))
}

func TestRecordTurn(t *testing.T) {
	partial := interruptedMessages()
	complete := append(append([]json.RawMessage(nil), partial...), json.RawMessage(`{"role":"tool","content":"value","tool_call_id":"pending-call"}`), textMessage("assistant", "done"))
	for _, tc := range []struct {
		name      string
		reason    acp.StopReason
		messages  []json.RawMessage
		failure   error
		committed bool
		wantErr   bool
	}{
		{name: "complete tool group", reason: acp.StopReasonEndTurn, messages: complete, committed: true},
		{name: "unfinished tool group", reason: acp.StopReasonEndTurn, messages: partial, wantErr: true},
		{name: "token limit", reason: acp.StopReasonMaxTokens, messages: partial},
		{name: "iteration limit", reason: acp.StopReasonMaxTurnRequests, messages: partial},
		{name: "refusal", reason: acp.StopReasonRefusal, messages: []json.RawMessage{textMessage("user", "request"), textMessage("assistant", "refused")}, committed: true},
		{name: "failure", messages: partial, failure: errors.New("failed"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := savedState{}
			err := state.record(agent.Result{StopReason: tc.reason, Messages: tc.messages}, tc.failure)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.committed {
				require.Equal(t, tc.messages, state.History)
				require.Empty(t, state.Interrupted)
			} else {
				require.Empty(t, state.History)
				require.Equal(t, []interruptedTurn{{StopReason: tc.reason, Messages: tc.messages}}, state.Interrupted)
			}
		})
	}
}

func TestInteractiveChat(t *testing.T) {
	t.Chdir(t.TempDir())
	const old = "enclave-agent-session.json"
	require.NoError(t, os.WriteFile(old, []byte("previous"), 0600))
	file := "chat.json"
	client := &demoClient{t: t}
	request := agent.Request{
		Model:      agent.ModelConfig{Auth: agent.EndpointCredential{Source: fixedSource{agent.Token{Value: "model-one"}}}},
		MCPServers: []agent.MCPServer{{Auth: agent.EndpointCredential{Source: fixedSource{agent.Token{Value: "mcp-one"}}}}},
		Outbound:   []agent.EndpointCredential{{Source: fixedSource{agent.Token{Value: "outbound-one"}}}},
	}
	next := promptBuilder(request, nil, "sprites", false)
	_, err := chatLoop(t.Context(), client, &savedState{}, next, "", strings.NewReader("first\nsecond\n/exit\n"))
	require.NoError(t, err)
	require.Equal(t, 2, client.turns)
	original, err := os.ReadFile(old)
	require.NoError(t, err)
	require.Equal(t, "previous", string(original))
	client = &demoClient{t: t}
	ref, err := chatLoop(t.Context(), client, &savedState{}, next, file, strings.NewReader("\nfirst\nsecond\n/exit\nignored\n"))
	require.NoError(t, err)
	require.Equal(t, 2, client.turns)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var state savedState
	require.NoError(t, loadState(data, &state))
	require.Equal(t, ref, state.Session)
	require.Len(t, state.History, 4)
	require.Equal(t, "first", messageText(t, state.History[0]))
	require.Equal(t, "second", messageText(t, state.History[2]))
}

func textMessage(role, content string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"role": role, "content": content})
	return data
}

func messageText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var m struct{ Content string }
	require.NoError(t, json.Unmarshal(raw, &m))
	return m.Content
}
