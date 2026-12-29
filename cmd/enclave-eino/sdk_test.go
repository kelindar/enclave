package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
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

func TestSDKWorkerDisconnectAfterTool(t *testing.T) {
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
	c, err := agent.New(box, agent.Config{Dir: t.TempDir(), IdleTimeout: time.Minute, Settings: agent.Settings{LocalTools: []string{"shell"}}, MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Type: "http", Name: "fixture", Url: server.URL + "/mcp"}}}}})
	require.NoError(t, err)
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req := agent.Turn{ID: "first", Input: []acp.ContentBlock{acp.TextBlock("turn 1")}}
	var ids, statuses []string
	collect := func(event agent.Event) error {
		ids = append(ids, event.TurnID)
		if event.Tool != nil {
			statuses = append(statuses, event.Tool.Status)
		}
		return nil
	}
	first, err := c.RunTurn(ctx, req, collect)
	require.NoError(t, err)
	require.True(t, first.Complete())
	require.Equal(t, []string{"in_progress", "completed"}, statuses)
	require.Equal(t, int32(1), gateway.Calls.Load())
	require.Equal(t, first.Session, c.Ref())
	req.ID = "lost"
	req.Input = []acp.ContentBlock{acp.TextBlock("turn 2")}
	ids = nil
	result, err := c.RunTurn(ctx, req, collect)
	var failure *sandbox.Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, sandbox.Unknown, failure.Outcome)
	require.Equal(t, "lost", result.TurnID)
	require.NotEmpty(t, ids)
	for _, id := range ids {
		require.Equal(t, "lost", id)
	}
	require.False(t, result.Complete())
	require.Equal(t, int32(2), gateway.Calls.Load())
	require.Equal(t, 1, p.starts)
}
