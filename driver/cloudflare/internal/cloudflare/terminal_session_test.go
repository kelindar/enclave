package cloudflare

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func socketBridge(t *testing.T, serve func(*websocket.Conn, *http.Request)) *Client {
	t.Helper()
	c := bridgeFixture(t, conformance.Exchange{Request: capabilitiesReply.Request, Response: `{"version":1,"operations":["terminal","terminal_attach","process"]}`})
	c.endpoint = conformance.Socket(t, serve)
	return c
}

func TestTerminal(t *testing.T) {
	ref := sandbox.CommandRef{Sandbox: demoRef, ID: "shell"}
	for name, tc := range map[string]struct {
		event string
		exit  bool
	}{
		"known exit":      {`{"type":"exit","result":{"exit_code":7}}`, true},
		"no code":         {`{"type":"exit"}`, false},
		"wrong type":      {`{"type":"closed","result":{"exit_code":7}}`, false},
		"malformed":       {"{", false},
		"lost connection": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			c := socketBridge(t, func(conn *websocket.Conn, r *http.Request) {
				assert.Equal(t, "/v1/sandboxes/demo/terminals/shell", r.URL.Path)
				var request struct {
					Type    string
					Command *sandbox.Command
				}
				assert.NoError(t, conn.ReadJSON(&request))
				if tc.exit {
					assert.Equal(t, "open", request.Type)
					assert.Equal(t, &sandbox.Command{Argv: []string{"sh"}}, request.Command)
				} else {
					assert.Equal(t, "attach", request.Type)
					assert.Nil(t, request.Command)
				}
				kind, input, err := conn.ReadMessage()
				assert.NoError(t, err)
				assert.Equal(t, websocket.BinaryMessage, kind)
				assert.Equal(t, "env", string(input))
				assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte("ok")))
				if tc.event != "" {
					assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(tc.event)))
				}
			})
			term := terminalFixture(t, c, ref, tc.exit)
			_, err := io.WriteString(term, "env")
			require.NoError(t, err)
			output, err := io.ReadAll(term)
			assert.Equal(t, "ok", string(output))
			code, known := term.ExitCode()
			assert.Equal(t, tc.exit, known)
			if tc.exit {
				assert.NoError(t, err)
				assert.Equal(t, 7, code)
			} else {
				assert.ErrorIs(t, err, sandbox.ErrUnknown)
			}
			assert.NoError(t, term.Close())
		})
	}
}

func terminalFixture(t *testing.T, c *Client, ref sandbox.CommandRef, open bool) sandbox.Terminal {
	t.Helper()
	if open {
		term, err := c.OpenTerminalWithRef(t.Context(), ref, sandbox.Command{Argv: []string{"sh"}})
		require.NoError(t, err)
		assert.Equal(t, ref, term.Ref())
		return term
	}
	term, err := c.AttachTerminal(t.Context(), ref)
	require.NoError(t, err)
	return term
}

func TestSocketGuards(t *testing.T) {
	c := bridgeFixture(t)
	_, err := c.OpenTerminal(t.Context(), demoRef, sandbox.Command{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.AttachTerminal(t.Context(), sandbox.CommandRef{Sandbox: demoRef, ID: ".."})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.OpenProcess(t.Context(), demoRef, sandbox.Command{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	c.ws.NetDialContext = func(context.Context, string, string) (net.Conn, error) { return nil, io.ErrClosedPipe }
	_, err = c.connectWebSocket(t.Context(), route{}, "connect")
	assert.ErrorIs(t, err, sandbox.ErrTemporary)
	c.auth = func(*http.Request) error { return io.ErrClosedPipe }
	_, err = c.connectWebSocket(t.Context(), route{}, "connect")
	assert.ErrorIs(t, err, sandbox.ErrAuth)
}

func TestProcessHandshake(t *testing.T) {
	for name, frame := range map[string]string{"no reply": "", "unexpected": `{"type":"ignored"}`, "lost exit": `{"type":"started"}`} {
		t.Run(name, func(t *testing.T) {
			c := socketBridge(t, func(conn *websocket.Conn, _ *http.Request) {
				_, _, err := conn.ReadMessage()
				assert.NoError(t, err)
				if frame != "" {
					assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(frame)))
				}
			})
			proc, err := c.OpenProcess(t.Context(), demoRef, sandbox.Command{Argv: []string{"cat"}})
			if name == "lost exit" {
				require.NoError(t, err)
				_, err = proc.Wait()
			}
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
		})
	}
}

func TestWriteFailures(t *testing.T) {
	cmd := sandbox.Command{Argv: []string{"cat"}}
	for name, tc := range map[string]struct {
		call func(*Client) error
		kind error
	}{
		"open": {func(c *Client) error { _, err := c.OpenTerminal(t.Context(), demoRef, cmd); return err }, sandbox.ErrUnknown},
		"attach": {func(c *Client) error {
			_, err := c.AttachTerminal(t.Context(), sandbox.CommandRef{Sandbox: demoRef, ID: "id"})
			return err
		}, sandbox.ErrTemporary},
		"process": {func(c *Client) error { _, err := c.OpenProcess(t.Context(), demoRef, cmd); return err }, sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			c := socketBridge(t, func(conn *websocket.Conn, _ *http.Request) {
				_, _, err := conn.ReadMessage()
				assert.Error(t, err)
			})
			c.ws = conformance.FailSocketWrite(0)
			err := tc.call(c)
			assert.ErrorIs(t, err, tc.kind)
			assert.ErrorIs(t, err, io.ErrClosedPipe)
		})
	}
	t.Run("acknowledgment", func(t *testing.T) {
		c := socketBridge(t, func(conn *websocket.Conn, _ *http.Request) {
			_, _, err := conn.ReadMessage()
			assert.NoError(t, err)
			assert.NoError(t, conn.WriteJSON(execEvent{Type: "started"}))
			assert.NoError(t, conn.WriteJSON(execEvent{Type: standardOutput, Data: []byte("a")}))
			_, _, err = conn.ReadMessage()
			assert.Error(t, err)
		})
		c.ws = conformance.FailSocketWrite(1)
		p, err := c.OpenProcess(t.Context(), demoRef, cmd)
		require.NoError(t, err)
		data, err := io.ReadAll(p.Stdout())
		assert.Equal(t, "a", string(data))
		assert.ErrorIs(t, err, io.ErrClosedPipe)
		_, err = p.Wait()
		assert.ErrorIs(t, err, sandbox.ErrUnknown)
	})
}
