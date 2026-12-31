package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/conformance"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkerProcess(t *testing.T) {
	if os.Getenv("ENCLAVE_TEST_WORKER") == "1" {
		main()
		os.Exit(0)
	}
	gateway := &conformance.EinoGateway{CustomHeaders: true}
	handler := gateway.Handler()
	var expected atomic.Value
	expected.Store("first")
	model := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			assert.Equal(t, expected.Load(), r.Header.Get(einowire.TurnHeader), r.URL.Path)
		}
		handler.ServeHTTP(w, r)
	}))
	defer model.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	servers := []acp.McpServer{{Http: &acp.McpServerHttpInline{Name: "fixture", Type: "http", Url: model.URL + "/mcp", Headers: []acp.HttpHeader{{Name: "X-MCP-Key", Value: "fixture-mcp-1"}}}}}
	cwd := t.TempDir()
	conn, peer, closeWorker := startWorker(t, ctx, model.URL)
	initialized, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	require.NoError(t, err)
	var supported bool
	require.NoError(t, initialized.Meta.Get("enclave.dev/eino", &supported))
	require.True(t, supported)
	require.Equal(t, workerVersion, initialized.AgentInfo.Version)
	var caps einowire.Capabilities
	require.NoError(t, initialized.Meta.Get(einowire.WorkerKey, &caps))
	require.Equal(t, einowire.Capabilities{Major: einowire.Major, TurnID: true, ToolEvents: true}, caps)
	created, err := conn.NewSession(ctx, acp.NewSessionRequest{Meta: einowire.TurnMeta("first"), Cwd: cwd, McpServers: servers})
	require.NoError(t, err)
	first := workerPrompt(t, ctx, conn, created.SessionId, []*schema.Message{}, "turn 1")
	require.Equal(t, int32(1), gateway.Calls.Load())
	require.Len(t, first, 4)
	require.Equal(t, schema.User, first[0].Role)
	require.Equal(t, schema.Assistant, first[1].Role)
	require.Len(t, first[1].ToolCalls, 1)
	require.Equal(t, schema.Tool, first[2].Role)
	require.Equal(t, first[1].ToolCalls[0].ID, first[2].ToolCallID)
	require.Equal(t, "fixture-value-1", first[3].Content)
	require.Contains(t, peer.text(), "fixture-")
	require.Contains(t, peer.text(), "value-1")
	expected.Store("warm")
	workerPrompt(t, ctx, conn, created.SessionId, first, "warm turn 1")
	closeWorker()
	expected.Store("cold")

	cold, _, closeCold := startWorker(t, ctx, model.URL)
	defer closeCold()
	_, err = cold.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	require.NoError(t, err)
	_, err = cold.ResumeSession(ctx, acp.ResumeSessionRequest{Meta: einowire.TurnMeta("cold"), Cwd: cwd, SessionId: created.SessionId, McpServers: servers})
	require.NoError(t, err)
	attachment := acp.ResourceLinkBlock("attachment", "fixture://attachment")
	attachment.ResourceLink.Meta, err = acp.NewMeta(map[string]any{"enclave.dev/mcp-server": "fixture"})
	require.NoError(t, err)
	second := workerPrompt(t, ctx, cold, created.SessionId, []*schema.Message{schema.UserMessage("caller-history fixture-value-1"), schema.AssistantMessage("prior-response", nil)}, "turn 2", attachment, acp.ResourceLinkBlock("image", "fixture://image"))
	require.Len(t, second, 4)
	require.True(t, gateway.SawHistory.Load())
	require.True(t, gateway.SawAttachment.Load())
	require.True(t, gateway.SawImage.Load())
	require.Len(t, second[0].UserInputMultiContent, 3)
	require.Equal(t, int32(2), gateway.Reads.Load())
	require.Equal(t, int32(3), gateway.Calls.Load())
	expected.Store("cancel")

	meta, err := acp.NewMeta(map[string]any{einowire.TurnKey: "cancel", "enclave.dev/eino": map[string]any{"history": []*schema.Message{}, "settings": map[string]any{}}})
	require.NoError(t, err)
	type promptResult struct {
		response acp.PromptResponse
		err      error
	}
	completed := make(chan promptResult, 1)
	go func() {
		response, err := cold.Prompt(ctx, acp.PromptRequest{SessionId: created.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("cancel-turn")}, Meta: meta})
		completed <- promptResult{response, err}
	}()
	select {
	case <-gateway.Blocked:
	case <-ctx.Done():
		t.Fatal("blocked inference never started")
	}
	require.NoError(t, cold.Cancel(ctx, acp.CancelNotification{SessionId: created.SessionId}))
	select {
	case result := <-completed:
		require.NoError(t, result.err)
		require.Equal(t, acp.StopReasonCancelled, result.response.StopReason)
	case <-ctx.Done():
		t.Fatal("worker did not confirm cancellation")
	}

	delete(meta, einowire.TurnKey)
	expected.Store("")
	_, err = cold.Prompt(ctx, acp.PromptRequest{SessionId: created.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("auth-turn")}, Meta: meta})
	var authError *acp.RequestError
	require.ErrorAs(t, err, &authError)
	require.Equal(t, -32000, authError.Code)
	require.Equal(t, int32(1), gateway.AuthFailures.Load())
	limitedMeta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: []json.RawMessage{}, Settings: einowire.Settings{MaxSteps: 1}}})
	require.NoError(t, err)
	limited, err := cold.Prompt(ctx, acp.PromptRequest{SessionId: created.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("turn 1")}, Meta: limitedMeta})
	require.NoError(t, err)
	require.Equal(t, acp.StopReasonMaxTurnRequests, limited.StopReason)

}

func localServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if os.IsPermission(err) || errors.Is(err, syscall.EPERM) {
		t.Skip("loopback listener unavailable in this environment")
	}
	require.NoError(t, err)
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	return server
}

type processPeer struct {
	acp.Client
	mu     sync.Mutex
	chunks []string
	tools  []einowire.ToolEvent
}

func (p *processPeer) SessionUpdate(_ context.Context, event acp.SessionNotification) error {
	if event.Update.ToolCall != nil || event.Update.ToolCallUpdate != nil {
		var tool einowire.ToolEvent
		_ = event.Meta.Get(einowire.ToolKey, &tool)
		p.mu.Lock()
		p.tools = append(p.tools, tool)
		p.mu.Unlock()
	}
	if chunk := event.Update.AgentMessageChunk; chunk != nil && chunk.Content.Text != nil {
		p.mu.Lock()
		p.chunks = append(p.chunks, chunk.Content.Text.Text)
		p.mu.Unlock()
	}
	return nil
}

func (p *processPeer) text() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.chunks...)
}

func (*processPeer) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{}}}, nil
}

func startWorker(t *testing.T, ctx context.Context, endpoint string) (*acp.ClientSideConnection, *processPeer, func()) {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerProcess$")
	cmd.Env = append(os.Environ(), "ENCLAVE_TEST_WORKER=1", "ENCLAVE_MODEL_URL="+endpoint+"/v1", "ENCLAVE_MODEL_NAME=fixture", "ENCLAVE_MODEL_HEADER=X-Model-Key", "ENCLAVE_MODEL_TOKEN=fixture-model-1", "ENCLAVE_MODEL_EXTERNAL=false")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	var once sync.Once
	stop := func() { once.Do(func() { _ = input.Close(); require.NoError(t, cmd.Wait()) }) }
	t.Cleanup(stop)
	peer := &processPeer{}
	return acp.NewClientSideConnection(peer, input, output), peer, stop
}

func workerPrompt(t *testing.T, ctx context.Context, conn *acp.ClientSideConnection, id acp.SessionId, history []*schema.Message, text string, attachments ...acp.ContentBlock) []*schema.Message {
	t.Helper()
	meta, err := acp.NewMeta(map[string]any{einowire.TurnKey: map[string]string{"turn 1": "first", "warm turn 1": "warm", "turn 2": "cold"}[text], einowire.Key: map[string]any{"history": history}})
	require.NoError(t, err)
	response, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: id, Prompt: append([]acp.ContentBlock{acp.TextBlock(text)}, attachments...), Meta: meta})
	require.NoError(t, err)
	require.Equal(t, acp.StopReasonEndTurn, response.StopReason)
	var result einowire.Result[*schema.Message]
	require.NoError(t, response.Meta.Get(einowire.Key, &result))
	return result.Messages
}

func TestWorkerLocalEvents(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(cwd+"/skills/report", 0755))
	require.NoError(t, os.WriteFile(cwd+"/skills/report/SKILL.md", []byte("---\nname: report\ndescription: make reports\n---\nUse the report format."), 0644))
	calls := []struct{ name, args, origin, status string }{
		{"write_file", fmt.Sprintf(`{"file_path":%q,"content":"ok"}`, cwd+"/file"), "filesystem", "completed"},
		{"skill", `{"skill":"report"}`, "skills", "completed"},
		{"execute", `{"command":"exit 7"}`, "shell", "failed"},
	}
	var round atomic.Int32
	model := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(round.Add(1)) - 1
		w.Header().Set("Content-Type", "text/event-stream")
		if n < len(calls) {
			c := calls[n]
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"%s","type":"function","function":{"name":"%s","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\n", c.name, c.name, c.args)
		} else {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer model.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn, peer, stop := startWorker(t, ctx, model.URL)
	defer stop()
	_, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	require.NoError(t, err)
	session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	require.NoError(t, err)
	meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: []json.RawMessage{}, Settings: einowire.Settings{LocalTools: []string{"shell", "filesystem", "skills"}}}})
	require.NoError(t, err)
	_, err = conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Meta: meta, Prompt: []acp.ContentBlock{acp.TextBlock("run")}})
	require.ErrorContains(t, err, "non-zero code 7")
	peer.mu.Lock()
	defer peer.mu.Unlock()
	require.Len(t, peer.tools, 2*len(calls))
	for i, c := range calls {
		start, end := peer.tools[2*i], peer.tools[2*i+1]
		require.Equal(t, c.name, start.ID)
		require.Equal(t, start.ID, end.ID)
		require.Equal(t, c.origin, start.Origin)
		require.Equal(t, "in_progress", start.Status)
		require.Equal(t, c.status, end.Status)
		require.GreaterOrEqual(t, end.DurationMS, int64(0))
		require.Equal(t, c.status == "failed", end.Error != "")
	}
}
