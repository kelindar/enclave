package main

import (
	"context"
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
	"github.com/kelindar/enclave/internal/qualification/chatrunner"
	"github.com/stretchr/testify/require"
)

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
	w := &worker{sessions: make(map[string]*session)}
	conn, start := newAgentConnection(w, b, b)
	w.peer.Store(conn)
	start()
	go func() { <-conn.Done(); w.close(); _ = b.Close() }()
	return &pipeWorker{a, conn.Done(), p.gateway}, nil
}

type pipeWorker struct {
	net.Conn
	done    <-chan struct{}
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
	return sandbox.Result{ExitCode: new(0)}, nil
}

type testChat struct {
	ref                    agent.Ref
	history                []*schema.Message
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
func (c *testChat) Commit(_ context.Context, id string, delta []*schema.Message) error {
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
		agent.WithLocalTools("shell"),
		agent.WithMCP(agent.MCPServer{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Type: "http", Name: "fixture", Url: server.URL + "/mcp"}}}),
	)
	require.NoError(t, err)
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	chat := &testChat{history: []*schema.Message{}}
	first, err := chatrunner.Run(ctx, chat, c, "first", []acp.ContentBlock{acp.TextBlock("turn 1")}, chat.history)
	require.Equal(t, first.Session, chat.ref)
	require.Equal(t, first.Messages, chat.history)
	require.NoError(t, err)
	require.True(t, first.Complete())
	require.Equal(t, []string{"in_progress", "completed"}, chat.statuses)
	require.Equal(t, int32(1), gateway.Calls.Load())
	require.Equal(t, first.Session, c.Ref())
	chat.ids = nil
	result, err := chatrunner.Run(ctx, chat, c, "lost", []acp.ContentBlock{acp.TextBlock("turn 2")}, chat.history)
	require.Equal(t, []string{"first"}, chat.commits)
	var failure *enclave.Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "unknown", string(failure.Outcome))
	require.Equal(t, "lost", result.TurnID)
	require.NotEmpty(t, chat.ids)
	for _, id := range chat.ids {
		require.Equal(t, "lost", id)
	}
	require.False(t, result.Complete())
	require.Equal(t, int32(2), gateway.Calls.Load())
	require.Equal(t, 1, p.starts)
}
