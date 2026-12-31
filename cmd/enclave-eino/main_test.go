package main

import (
	"context"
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
		if r.Method == http.MethodPost {
			assert.Equal(t, expected.Load(), r.Header.Get(einowire.TurnHeader), r.URL.Path)
		}
		handler.ServeHTTP(w, r)
	}))
	defer model.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	servers := []acp.McpServer{{Http: &acp.McpServerHttpInline{
		Name: fixtureName, Type: httpTransport, Url: model.URL + "/mcp",
		Headers: []acp.HttpHeader{{Name: "X-MCP-Key", Value: "fixture-mcp-1"}},
	}}}
	cwd := t.TempDir()
	warm := startWorker(ctx, t, model.URL)
	created, err := warm.NewSession(ctx, acp.NewSessionRequest{Meta: einowire.TurnMeta("first"), Cwd: cwd, McpServers: servers})
	require.NoError(t, err)
	warm.id = created.SessionId
	first := warm.prompt(ctx, t, "first", []*schema.Message{}, acp.TextBlock("turn 1"))
	assert.Equal(t, int32(1), gateway.Calls.Load())
	checkFirstTurn(t, first, warm.peer)
	expected.Store("warm")
	warm.prompt(ctx, t, "warm", first, acp.TextBlock("warm turn 1"))
	warm.stop()

	expected.Store("cold")
	cold := startWorker(ctx, t, model.URL)
	defer cold.stop()
	cold.id = created.SessionId
	_, err = cold.ResumeSession(ctx, acp.ResumeSessionRequest{Meta: einowire.TurnMeta("cold"), Cwd: cwd, SessionId: cold.id, McpServers: servers})
	require.NoError(t, err)
	cold.checkAttachments(ctx, t, gateway)
	expected.Store("cancel")
	cold.checkCancellation(ctx, t, gateway)
	expected.Store("")
	cold.checkLimits(ctx, t, gateway)
}

func checkFirstTurn(t *testing.T, first []*schema.Message, peer *processPeer) {
	t.Helper()
	require.Len(t, first, 4)
	assert.Equal(t, schema.User, first[0].Role)
	assert.Equal(t, schema.Assistant, first[1].Role)
	require.Len(t, first[1].ToolCalls, 1)
	assert.Equal(t, schema.Tool, first[2].Role)
	assert.Equal(t, first[1].ToolCalls[0].ID, first[2].ToolCallID)
	assert.Equal(t, "fixture-value-1", first[3].Content)
	assert.Contains(t, peer.text(), "fixture-")
	assert.Contains(t, peer.text(), "value-1")
}

type workerProcess struct {
	*acp.ClientSideConnection
	id   acp.SessionId
	peer *processPeer
	stop func()
}

func (p *workerProcess) checkAttachments(ctx context.Context, t *testing.T, gateway *conformance.EinoGateway) {
	t.Helper()
	attachment := acp.ResourceLinkBlock("attachment", "fixture://attachment")
	require.NoError(t, attachment.ResourceLink.Meta.Set(mcpServerKey, fixtureName))
	history := []*schema.Message{schema.UserMessage("caller-history fixture-value-1"), schema.AssistantMessage("prior-response", nil)}
	second := p.prompt(ctx, t, "cold", history, acp.TextBlock("turn 2"), attachment, acp.ResourceLinkBlock("image", "fixture://image"))
	require.Len(t, second, 4)
	assert.True(t, gateway.SawHistory.Load())
	assert.True(t, gateway.SawAttachment.Load())
	assert.True(t, gateway.SawImage.Load())
	assert.Len(t, second[0].UserInputMultiContent, 3)
	assert.Equal(t, int32(2), gateway.Reads.Load())
	assert.Equal(t, int32(3), gateway.Calls.Load())
}

func (p *workerProcess) checkCancellation(ctx context.Context, t *testing.T, gateway *conformance.EinoGateway) {
	t.Helper()
	meta := einowire.TurnMeta("cancel")
	require.NoError(t, meta.Set(einowire.Key, einowire.Prompt{History: []einowire.Message{}}))
	type promptResult struct {
		response acp.PromptResponse
		err      error
	}
	done := make(chan promptResult, 1)
	go func() {
		response, err := p.Prompt(ctx, acp.PromptRequest{SessionId: p.id, Prompt: []acp.ContentBlock{acp.TextBlock("cancel-turn")}, Meta: meta})
		done <- promptResult{response, err}
	}()
	select {
	case <-gateway.Blocked:
	case <-ctx.Done():
		t.Fatal("blocked inference never started")
	}
	require.NoError(t, p.Cancel(ctx, acp.CancelNotification{SessionId: p.id}))
	select {
	case result := <-done:
		require.NoError(t, result.err)
		assert.Equal(t, acp.StopReasonCancelled, result.response.StopReason)
	case <-ctx.Done():
		t.Fatal("worker did not confirm cancellation")
	}
}

func (p *workerProcess) checkLimits(ctx context.Context, t *testing.T, gateway *conformance.EinoGateway) {
	t.Helper()
	var meta acp.Meta
	turn := einowire.Prompt{History: []einowire.Message{}}
	require.NoError(t, meta.Set(einowire.Key, turn))
	_, err := p.Prompt(ctx, acp.PromptRequest{SessionId: p.id, Prompt: []acp.ContentBlock{acp.TextBlock("auth-turn")}, Meta: meta})
	var authError *acp.RequestError
	require.ErrorAs(t, err, &authError)
	assert.Equal(t, -32000, authError.Code)
	assert.Equal(t, int32(1), gateway.AuthFailures.Load())

	turn.Settings.MaxSteps = 1
	require.NoError(t, meta.Set(einowire.Key, turn))
	limited, err := p.Prompt(ctx, acp.PromptRequest{SessionId: p.id, Prompt: []acp.ContentBlock{acp.TextBlock("turn 1")}, Meta: meta})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonMaxTurnRequests, limited.StopReason)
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
		if err := event.Meta.Get(einowire.ToolKey, &tool); err != nil && !errors.Is(err, acp.ErrMetaKeyNotFound) {
			return err
		}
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

func startWorker(ctx context.Context, t *testing.T, endpoint string) *workerProcess {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerProcess$")
	cmd.Env = append(os.Environ(), "ENCLAVE_TEST_WORKER=1", "ENCLAVE_MODEL_URL="+endpoint+"/v1", "ENCLAVE_MODEL_NAME=fixture", "ENCLAVE_MODEL_HEADER=X-Model-Key", "ENCLAVE_MODEL_TOKEN=fixture-model-1", "ENCLAVE_MODEL_EXTERNAL=false")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	require.NoError(t, err)
	output, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	stop := sync.OnceFunc(func() {
		assert.NoError(t, input.Close())
		require.NoError(t, cmd.Wait())
	})
	t.Cleanup(stop)
	peer := &processPeer{}
	conn := acp.NewClientSideConnection(peer, input, output)
	initialized, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	require.NoError(t, err)
	var supported bool
	require.NoError(t, initialized.Meta.Get(einowire.Key, &supported))
	assert.True(t, supported)
	require.NotNil(t, initialized.AgentInfo)
	assert.Equal(t, workerVersion, initialized.AgentInfo.Version)
	var caps einowire.Capabilities
	require.NoError(t, initialized.Meta.Get(einowire.WorkerKey, &caps))
	assert.Equal(t, einowire.Capabilities{Major: einowire.Major, TurnID: true, ToolEvents: true}, caps)
	return &workerProcess{ClientSideConnection: conn, peer: peer, stop: stop}
}

func (p *workerProcess) prompt(ctx context.Context, t *testing.T, turnID string, history []*schema.Message, content ...acp.ContentBlock) []*schema.Message {
	t.Helper()
	meta := einowire.TurnMeta(turnID)
	require.NoError(t, meta.Set(einowire.Key, prompt{History: history}))
	response, err := p.Prompt(ctx, acp.PromptRequest{SessionId: p.id, Prompt: content, Meta: meta})
	require.NoError(t, err)
	assert.Equal(t, acp.StopReasonEndTurn, response.StopReason)
	var result einowire.Result[*schema.Message]
	require.NoError(t, response.Meta.Get(einowire.Key, &result))
	return result.Messages
}

func TestWorkerLocalEvents(t *testing.T) {
	cwd := skillWorkspace(t)
	calls := []struct{ name, args, origin, status string }{
		{"write_file", fmt.Sprintf(`{"file_path":%q,"content":"ok"}`, cwd+"/file"), fileTools, completed},
		{"skill", `{"skill":"report"}`, skillTools, completed},
		{executeTool, `{"command":"exit 7"}`, shellTools, failed},
	}
	var round atomic.Int32
	model := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(round.Add(1)) - 1
		w.Header().Set("Content-Type", "text/event-stream")
		if n < len(calls) {
			c := calls[n]
			_, err := fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"%s","type":"function","function":{"name":"%s","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\n", c.name, c.name, c.args)
			assert.NoError(t, err)
		} else {
			_, err := fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
			assert.NoError(t, err)
		}
		_, err := fmt.Fprint(w, "data: [DONE]\n\n")
		assert.NoError(t, err)
	}))
	defer model.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn := startWorker(ctx, t, model.URL)
	defer conn.stop()
	peer := conn.peer
	session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	require.NoError(t, err)
	meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: []einowire.Message{}, Settings: einowire.Settings{LocalTools: []string{shellTools, fileTools, skillTools}}}})
	require.NoError(t, err)
	_, err = conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Meta: meta, Prompt: []acp.ContentBlock{acp.TextBlock("run")}})
	require.ErrorContains(t, err, "non-zero code 7")
	peer.mu.Lock()
	defer peer.mu.Unlock()
	require.Len(t, peer.tools, 2*len(calls))
	for i, c := range calls {
		start, end := peer.tools[2*i], peer.tools[2*i+1]
		assert.Equal(t, c.name, start.ID)
		assert.Equal(t, start.ID, end.ID)
		assert.Equal(t, c.origin, start.Origin)
		assert.Equal(t, started, start.Status)
		assert.Equal(t, c.status, end.Status)
		assert.GreaterOrEqual(t, end.DurationMS, int64(0))
		assert.Equal(t, c.status == failed, end.Error != "")
	}
}
