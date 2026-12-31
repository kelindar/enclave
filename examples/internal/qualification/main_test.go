package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/qualification/demo"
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
	require.Equal(t, "continue", continued.History[7].Content)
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
	require.NoError(t, emit(agent.Event{Tool: &agent.ToolEvent{Name: "lookup"}}))
	for _, update := range []acp.SessionUpdate{{}, acp.UpdateAgentMessageText("response"), {AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{}}} {
		require.NoError(t, emit(agent.Event{Update: &acp.SessionNotification{Update: update}}))
	}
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
	return agent.Result{Session: ref, StopReason: acp.StopReasonEndTurn, Messages: []agent.Message{textMessage("user", prompt), textMessage("assistant", prompt)}}, nil
}

func (c *demoClient) Cancel(_ context.Context, ref agent.SessionRef) error {
	c.cancelled <- ref
	return nil
}

func interruptedMessages() []agent.Message {
	return []agent.Message{textMessage("user", "cancel"), {Role: "assistant", ToolCalls: []einowire.ToolCall{{ID: "pending-call", Type: "function", Name: "lookup", Arguments: "{}"}}}}
}

func TestReconcileHistory(t *testing.T) {
	previous := []agent.Message{textMessage("user", "first"), textMessage("assistant", "answer")}
	partial := interruptedMessages()
	state := savedState{History: append(previous, partial...)}
	require.NoError(t, state.reconcileHistory())
	require.Equal(t, previous, state.History)
	require.Len(t, state.Interrupted, 1)
	require.Equal(t, partial, state.Interrupted[0].Messages)
	// Reusing the history's backing array must not overwrite the archived turn.
	require.NoError(t, state.record(agent.Result{StopReason: acp.StopReasonEndTurn, Messages: []agent.Message{textMessage("user", "next"), textMessage("assistant", "next answer")}}, nil))
	require.Equal(t, partial, state.Interrupted[0].Messages)
	require.NoError(t, agent.ValidateHistory(state.History))
}

func TestRecordTurn(t *testing.T) {
	partial := interruptedMessages()
	complete := append(append([]agent.Message(nil), partial...), agent.Message{Role: "tool", Content: "value", ToolCallID: "pending-call"}, textMessage("assistant", "done"))
	for _, tc := range []struct {
		name      string
		reason    acp.StopReason
		messages  []agent.Message
		failure   error
		committed bool
		wantErr   bool
	}{
		{name: "complete tool group", reason: acp.StopReasonEndTurn, messages: complete, committed: true},
		{name: "unfinished tool group", reason: acp.StopReasonEndTurn, messages: partial, wantErr: true},
		{name: "token limit", reason: acp.StopReasonMaxTokens, messages: partial},
		{name: "iteration limit", reason: acp.StopReasonMaxTurnRequests, messages: partial},
		{name: "refusal", reason: acp.StopReasonRefusal, messages: []agent.Message{textMessage("user", "request"), textMessage("assistant", "refused")}, committed: true},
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
	next := promptBuilder(request, nil, fixtureSprites, false)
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
	require.Equal(t, "first", state.History[0].Content)
	require.Equal(t, "second", state.History[2].Content)
}

func textMessage(role, content string) agent.Message {
	return agent.Message{Role: einowire.Role(role), Content: content}
}

func clearAgentEnv(t *testing.T) {
	t.Helper()
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "ENCLAVE_AGENT_") {
			t.Setenv(key, "")
		}
	}
}
func TestCLI(t *testing.T) {
	data, err := os.ReadFile("testdata/cli.json")
	require.NoError(t, err)
	var cases []struct {
		Args                   []string
		Argv, Model, URL, Want string
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	clearAgentEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("SPRITES_TOKEN", "fixture")
	require.NoError(t, os.WriteFile("bad", []byte("invalid"), 0600))
	input, err := os.Open(os.DevNull)
	require.NoError(t, err)
	old := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = old; require.NoError(t, input.Close()) })
	for _, tc := range cases {
		t.Run(strings.Join(tc.Args, " "), func(t *testing.T) {
			t.Setenv("ENCLAVE_AGENT_ARGV", tc.Argv)
			t.Setenv("ENCLAVE_AGENT_MODEL", tc.Model)
			t.Setenv("ENCLAVE_AGENT_MODEL_URL", tc.URL)
			err := run(flag.NewFlagSet("test", flag.ContinueOnError), tc.Args)
			if tc.Want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.Want)
		})
	}
}

func TestEndpointSettings(t *testing.T) {
	clearAgentEnv(t)
	var state savedState
	env := demo.Env{"ENCLAVE_AGENT_MCP_URL": "https://tools.example", "ENCLAVE_AGENT_OUTBOUND_URL": "https://service.example", "ENCLAVE_AGENT_MCP_RESOURCE_URI": "file:///a"}
	for _, endpoint := range []string{"MODEL", "MCP", "OUTBOUND", "NEXT_OUTBOUND", "NEXT_MODEL", "NEXT_MCP"} {
		prefix := "ENCLAVE_AGENT_" + endpoint
		t.Setenv(prefix+"_TOKEN", "token")
		t.Setenv(prefix+"_EXPIRES_AT", "bad")
		req, err := state.request(env)
		if strings.HasPrefix(endpoint, "NEXT_") {
			require.NoError(t, err)
			_, err = promptBuilder(req, env, fixtureSprites, false)(2, "rotate")
		}
		require.ErrorContains(t, err, prefix+"_EXPIRES_AT")
		t.Setenv(prefix+"_EXPIRES_AT", "2030-01-01T00:00:00Z")
	}
	req, err := state.request(env)
	require.NoError(t, err)
	next := promptBuilder(req, env, fixtureSprites, false)
	first, err := next(0, "first")
	require.NoError(t, err)
	require.Len(t, first.Input, 2)
	rotated, err := next(2, "rotate")
	require.NoError(t, err)
	require.Equal(t, agent.External, rotated.Outbound[0].Delivery)
	require.NotNil(t, rotated.MCPServers[0].Auth.Source)
	_, err = promptBuilder(req, env, "upstash", true)(2, "rotate")
	require.ErrorContains(t, err, "mutable")
	state.Session.Sandbox.ID = savedID
	_, err = state.request(env)
	require.ErrorContains(t, err, "no agent session")
}

func TestChatErrors(t *testing.T) {
	clearAgentEnv(t)
	ctx := t.Context()
	var s savedState
	next := promptBuilder(agent.Request{}, nil, fixtureSprites, false)
	_, err := chatLoop(ctx, nil, &s, next, "", iotest.ErrReader(io.ErrUnexpectedEOF))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	_, err = chatLoop(ctx, nil, &s, func(int, string) (agent.Request, error) { return agent.Request{}, io.ErrClosedPipe }, "", strings.NewReader("hello"))
	require.ErrorIs(t, err, io.ErrClosedPipe)
	s.History = []agent.Message{{Role: "unknown"}}
	_, err = chatLoop(ctx, nil, &s, next, "", strings.NewReader("hello"))
	require.Error(t, err)
	s.Session.SessionID = "ready"
	s.Session.Sandbox.ID = savedID
	_, err = s.request(nil)
	require.NoError(t, err)
	require.NoError(t, s.cleanup(ctx, s.Session, "", false, func(context.Context, sandbox.SandboxRef) error { return nil }))
	require.Error(t, saveState(filepath.Join(t.TempDir(), "missing", "state"), s))
}

func TestPromptRotation(t *testing.T) {
	clearAgentEnv(t)
	req := agent.Request{Outbound: []agent.EndpointCredential{{URL: "https://example.org"}}}
	next := promptBuilder(req, nil, "upstash", false)
	for i := range 3 {
		got, err := next(i, "prompt")
		require.NoError(t, err)
		require.Equal(t, i == 0, len(got.Outbound) > 0)
	}
	got, err := promptBuilder(req, nil, "upstash", true)(0, "prompt")
	require.NoError(t, err)
	require.Empty(t, got.Outbound)
	t.Setenv("ENCLAVE_AGENT_NEXT_MCP_TOKEN", "token")
	_, err = next(2, "prompt")
	require.NoError(t, err)
}

const savedID = "existing"

func TestConfigFailures(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("ENCLAVE_CLOUDFLARE_URL", "%")
	_, _, err := providerClient(bridgeName, nil)
	require.Error(t, err)
	require.NoError(t, os.WriteFile("go.mod", nil, 0600))
	require.NoError(t, os.WriteFile(".env", []byte("bad"), 0600))
	require.ErrorContains(t, run(flag.NewFlagSet("test", flag.ContinueOnError), []string{"-chat"}), ".env")
}

type interruptedClient struct{ turnClient }

func (interruptedClient) Run(_ context.Context, _ agent.Request, emit agent.EventHandler) (agent.Result, error) {
	ref := agent.SessionRef{Sandbox: sandbox.SandboxRef{ID: "new-workspace"}}
	return agent.Result{Session: ref}, emit(agent.Event{Type: agent.SessionReady, Session: &ref})
}
func TestPersistenceErrors(t *testing.T) {
	orphan := savedState{History: interruptedMessages()[1:]}
	require.Error(t, orphan.reconcileHistory())
	state := savedState{Pending: &pendingCreation{Provider: fixtureSprites, RequestID: "new"}}
	_, err := runPrompts(t.Context(), interruptedClient{}, &state, []agent.Request{{}}, filepath.Join(t.TempDir(), "missing", "journal"), 0)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotNil(t, state.Pending)
}
