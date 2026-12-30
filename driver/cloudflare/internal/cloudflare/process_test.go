package cloudflare

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loopbackServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("loopback listener unavailable")
	}
	require.NoError(t, err)
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func TestRawProcessFrames(t *testing.T) {
	acked := make(chan struct{}, 1)
	server := loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test", r.Header.Get("Authorization"))
		if r.URL.Path == "/v1/capabilities" {
			_, _ = io.WriteString(w, `{"version":1,"operations":["process"]}`)
			return
		}
		assert.Equal(t, "/v1/sandboxes/demo/process", r.URL.Path)
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var open struct {
			Type    string          `json:"type"`
			Command sandbox.Command `json:"command"`
		}
		if !assert.NoError(t, conn.ReadJSON(&open)) {
			return
		}
		assert.Equal(t, "open", open.Type)
		assert.Equal(t, []string{"cat"}, open.Command.Argv)
		if !assert.NoError(t, conn.WriteJSON(execEvent{Type: "started"})) {
			return
		}
		var frame execEvent
		if !assert.NoError(t, conn.ReadJSON(&frame)) {
			return
		}
		assert.Equal(t, "stdin", frame.Type)
		assert.Equal(t, []byte("hello"), frame.Data)
		if !assert.NoError(t, conn.WriteJSON(execEvent{Type: "stdout", Data: []byte("hello")})) {
			return
		}
		if !assert.NoError(t, conn.ReadJSON(&frame)) {
			return
		}
		assert.Equal(t, "output_ack", frame.Type)
		if !assert.NoError(t, conn.WriteJSON(execEvent{Type: "stderr", Data: []byte("diagnostic")})) {
			return
		}
		if !assert.NoError(t, conn.ReadJSON(&frame)) {
			return
		}
		assert.Equal(t, "output_ack", frame.Type)
		acked <- struct{}{}
		if !assert.NoError(t, conn.ReadJSON(&frame)) {
			return
		}
		assert.Equal(t, "stdin_close", frame.Type)
		assert.NoError(t, conn.WriteJSON(execEvent{Type: "exit", Result: sandbox.Result{ExitCode: new(7)}}))
	}))
	client, err := New(Config{Endpoint: server.URL, Authenticate: func(r *http.Request) error { r.Header.Set("Authorization", "Bearer test"); return nil }})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	process, err := client.OpenProcess(ctx, demoRef, sandbox.Command{Argv: []string{"cat"}})
	require.NoError(t, err)
	defer process.Close()
	_, err = io.WriteString(process.Stdin(), "hello")
	require.NoError(t, err)
	stdout, stderr := make([]byte, 5), make([]byte, 10)
	_, err = io.ReadFull(process.Stdout(), stdout)
	require.NoError(t, err)
	require.Equal(t, "hello", string(stdout))
	_, err = io.ReadFull(process.Stderr(), stderr)
	require.NoError(t, err)
	require.Equal(t, "diagnostic", string(stderr))
	select {
	case <-acked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.NoError(t, process.Stdin().Close())
	result, err := process.Wait()
	require.NoError(t, err)
	require.Equal(t, new(7), result.ExitCode)
}

func TestWebSocketHandshakeClassification(t *testing.T) {
	type rejection struct {
		status int
		body   string
	}
	var reply atomic.Value
	server := loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/capabilities" {
			_, _ = io.WriteString(w, `{"version":1,"operations":["process","terminal","terminal_attach"]}`)
			return
		}
		w.Header().Set("X-Request-ID", "fixture-request")
		current := reply.Load().(rejection)
		w.WriteHeader(current.status)
		_, _ = io.WriteString(w, current.body)
	}))
	client, err := New(Config{Endpoint: server.URL})
	require.NoError(t, err)
	for _, tc := range []struct {
		status int
		body   string
		kind   error
	}{
		{http.StatusConflict, `{"code":"state"}`, sandbox.ErrState},
		{http.StatusConflict, `{"code":"stale"}`, sandbox.ErrStale},
		{http.StatusConflict, `{}`, sandbox.ErrState},
		{http.StatusUnauthorized, `{}`, sandbox.ErrAuth},
		{http.StatusNotFound, `{}`, sandbox.ErrNotFound},
		{http.StatusTooManyRequests, `{}`, sandbox.ErrRateLimit},
	} {
		reply.Store(rejection{tc.status, tc.body})
		for _, connect := range []func() error{
			func() error {
				_, err := client.OpenProcess(t.Context(), demoRef, sandbox.Command{Argv: []string{"cat"}})
				return err
			},
			func() error {
				_, err := client.OpenTerminal(t.Context(), demoRef, sandbox.Command{Argv: []string{"cat"}})
				return err
			},
			func() error {
				_, err := client.AttachTerminal(t.Context(), sandbox.CommandRef{Sandbox: demoRef, ID: "terminal"})
				return err
			},
		} {
			err := connect()
			require.ErrorIs(t, err, tc.kind)
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, sandbox.Rejected, failure.Outcome)
			require.Equal(t, "fixture-request", failure.RequestID)
		}
	}
}
