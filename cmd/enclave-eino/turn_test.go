package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/qualification/chatrunner"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelTermination(t *testing.T) {
	gateway := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) == 0 {
			http.Error(w, "invalid input", 400)
			return
		}
		finish := request.Messages[len(request.Messages)-1].Content
		w.Header().Set("Content-Type", "text/event-stream")
		_, err := fmt.Fprint(w, `data: {"id":"fixture","object":"chat.completion.chunk","created":1,"model":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`+"\n\n")
		assert.NoError(t, err)
		_, err = fmt.Fprintf(w, `data: {"id":"fixture","object":"chat.completion.chunk","created":1,"model":"fixture","choices":[{"index":0,"delta":{},"finish_reason":%q}]}`+"\n\ndata: [DONE]\n\n", finish)
		assert.NoError(t, err)
	}))
	defer gateway.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn := startWorker(ctx, t, gateway.URL)
	defer conn.stop()
	session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir()})
	require.NoError(t, err)
	meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: []einowire.Message{}}})
	require.NoError(t, err)
	for finish, want := range map[string]acp.StopReason{
		"length": acp.StopReasonMaxTokens, "content_filter": acp.StopReasonRefusal, finishStop: acp.StopReasonEndTurn,
	} {
		t.Run(finish, func(t *testing.T) {
			response, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(finish)}, Meta: meta})
			require.NoError(t, err)
			assert.Equal(t, want, response.StopReason)
			var result einowire.Result[*schema.Message]
			require.NoError(t, response.Meta.Get(einowire.Key, &result))
			require.NotEmpty(t, result.Messages)
			assert.Equal(t, "partial", result.Messages[len(result.Messages)-1].Content)
		})
	}
}

type pipeProvider struct {
	sandbox.Driver
	gateway *conformance.EinoGateway
	starts  int
}

func (p *pipeProvider) Status(context.Context, sandbox.SandboxRef) (sandbox.Status, error) {
	return sandbox.Status{State: sandbox.Running}, nil
}
func (p *pipeProvider) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	p.starts++
	a, b := net.Pipe()
	w, start := newWorker(b, b)
	start()
	process := &pipeWorker{Conn: a, done: make(chan struct{}), gateway: p.gateway}
	go func() {
		<-w.peer.Done()
		w.close()
		process.err = b.Close()
		close(process.done)
	}()
	return process, nil
}

type pipeWorker struct {
	net.Conn
	done    chan struct{}
	err     error
	gateway *conformance.EinoGateway
}

func (w *pipeWorker) Stdin() io.WriteCloser { return w.Conn }
func (w *pipeWorker) Stdout() io.Reader     { return w }
func (w *pipeWorker) Stderr() io.Reader     { return strings.NewReader("") }
func (w *pipeWorker) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.gateway.Calls.Load() > 1 {
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}
func (w *pipeWorker) Wait() (sandbox.Result, error) {
	<-w.done
	return sandbox.Result{ExitCode: new(0)}, w.err
}

type testChat struct {
	ref                    agent.Ref
	history                []agent.Message
	ids, statuses, commits []string
}

func (c *testChat) SaveSession(_ context.Context, ref agent.Ref) error { c.ref = ref; return nil }
func (c *testChat) Publish(_ context.Context, e agent.Event) error {
	if e.Type == agent.SessionReady && c.ref != *e.Session {
		return io.ErrUnexpectedEOF
	}
	c.ids = append(c.ids, e.TurnID)
	if e.Tool != nil {
		c.statuses = append(c.statuses, e.Tool.Status)
	}
	return nil
}
func (c *testChat) Commit(_ context.Context, id string, delta []agent.Message) error {
	c.commits = append(c.commits, id)
	c.history = append(c.history, delta...)
	return nil
}

func TestChatRunnerDisconnect(t *testing.T) {
	gateway := &conformance.EinoGateway{LocalTool: true}
	handler := gateway.Handler()
	server := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service := "model"
		if r.URL.Path == "/mcp" {
			service = "mcp"
		}
		r.Header.Set("Authorization", "Bearer fixture-"+service+"-1")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("ENCLAVE_MODEL_URL", server.URL+"/v1")
	t.Setenv("ENCLAVE_MODEL_NAME", "fixture")
	t.Setenv("ENCLAVE_MODEL_EXTERNAL", "true")
	p := &pipeProvider{gateway: gateway}
	box, err := enclave.Open(t.Context(), sandbox.Configure(p, nil, nil), enclave.Ref{Provider: "local", ID: "test"})
	require.NoError(t, err)
	c, err := agent.Create(box,
		agent.WithDir(t.TempDir()), agent.WithSettings(agent.Settings{IdleTimeout: time.Minute}),
		agent.WithLocalTools(shellTools),
		agent.WithMCP(agent.MCPServer{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Type: httpTransport, Name: fixtureName, Url: server.URL + "/mcp"}}}),
	)
	require.NoError(t, err)
	defer func() { assert.NoError(t, c.Close()) }()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	chat := &testChat{history: []agent.Message{}}
	first, err := chatrunner.Run(ctx, chat, c, agent.Turn{ID: "first", Input: []acp.ContentBlock{acp.TextBlock("turn 1")}, History: chat.history})
	require.NoError(t, err)
	assert.Equal(t, first.Session, chat.ref)
	assert.Equal(t, first.Messages, chat.history)
	assert.True(t, first.Complete())
	assert.Equal(t, []string{started, completed}, chat.statuses)
	assert.Equal(t, int32(1), gateway.Calls.Load())
	assert.Equal(t, first.Session, c.Ref())
	chat.ids = nil
	result, err := chatrunner.Run(ctx, chat, c, agent.Turn{ID: "lost", Input: []acp.ContentBlock{acp.TextBlock("turn 2")}, History: chat.history})
	assert.Equal(t, []string{"first"}, chat.commits)
	var failure *enclave.Error
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, "unknown", string(failure.Outcome))
	assert.Equal(t, "lost", result.TurnID)
	require.NotEmpty(t, chat.ids)
	for _, id := range chat.ids {
		assert.Equal(t, "lost", id)
	}
	assert.False(t, result.Complete())
	assert.Equal(t, int32(2), gateway.Calls.Load())
	assert.Equal(t, 1, p.starts)
}

func TestPromptErrors(t *testing.T) {
	t.Setenv("ENCLAVE_MODEL_URL", "")
	valid := acp.Meta{einowire.Key: json.RawMessage(`{"history":[]}`)}
	badTurn := einowire.TurnMeta("not valid")
	badTurn[einowire.Key] = valid[einowire.Key]
	text := acp.TextBlock("hi")
	unsupported := acp.AudioBlock("AQ==", "audio/wav")
	for name, tc := range map[string]struct {
		id     acp.SessionId
		meta   acp.Meta
		block  acp.ContentBlock
		cancel bool
		want   string
	}{
		"unknown session": {want: "unknown session"},
		"missing history": {id: "id", want: invalidParams},
		"bad turn":        {id: "id", meta: badTurn, block: text, want: invalidParams},
		"unsupported":     {id: "id", meta: valid, block: unsupported, want: "unsupported prompt"},
		"empty":           {id: "id", meta: valid, block: acp.TextBlock(""), want: "no supported content"},
		"missing model":   {id: "id", meta: valid, block: text, want: "ENCLAVE_MODEL_URL"},
		"cancelled input": {id: "id", meta: valid, block: unsupported, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := worker{sessions: map[acp.SessionId]*session{"id": {}}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			response, err := w.Prompt(ctx, acp.PromptRequest{SessionId: tc.id, Meta: tc.meta, Prompt: []acp.ContentBlock{tc.block}})
			if !tc.cancel {
				assert.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, acp.StopReasonCancelled, response.StopReason)
			assert.JSONEq(t, `{"messages":[]}`, string(response.Meta[einowire.Key]))
		})
	}
}
