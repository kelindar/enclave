package cloudflare

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

type terminalIO = execwire.Terminal
type Terminal struct {
	*terminalIO
	ref sandbox.CommandRef
}

var _ sandbox.Terminal = (*Terminal)(nil)
var _ sandbox.TerminalOpener = (*Client)(nil)
var _ sandbox.TerminalAttacher = (*Client)(nil)

func (c *Client) OpenTerminal(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Terminal, error) {
	return execwire.AsTerminal(c.OpenTerminalWithRef(ctx, sandbox.CommandRef{Sandbox: ref, ID: strings.ToLower(rand.Text())}, cmd))
}
func (c *Client) OpenTerminalWithRef(ctx context.Context, ref sandbox.CommandRef, cmd sandbox.Command) (*Terminal, error) {
	if err := sandbox.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	return c.connectTerminal(ctx, ref, &cmd)
}
func (c *Client) AttachTerminal(ctx context.Context, ref sandbox.CommandRef) (sandbox.Terminal, error) {
	return execwire.AsTerminal(c.connectTerminal(ctx, ref, nil))
}
func (c *Client) connectTerminal(ctx context.Context, ref sandbox.CommandRef, cmd *sandbox.Command) (*Terminal, error) {
	mode, capability := "open", "terminal"
	if cmd == nil {
		mode, capability = "attach", "terminal_attach"
	}
	target := c.commandRoute(ctx, ref, "terminals", capability, "validate terminal ID")
	if target.Err != nil {
		return nil, target.Err
	}
	const op = "connect Cloudflare terminal"
	conn, err := c.connectWebSocket(ctx, target, op)
	if err != nil {
		return nil, err
	}
	if err := conn.WriteJSON(struct {
		Type    string           `json:"type"`
		Command *sandbox.Command `json:"command,omitempty"`
	}{mode, cmd}); err != nil {
		conn.Close()
		if cmd != nil {
			return nil, &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
		}
		return nil, &sandbox.Error{Op: op, Kind: sandbox.ErrTemporary, Cause: err}
	}
	next := func() (io.Reader, *int, error) {
		kind, reader, err := conn.NextReader()
		if err != nil {
			return nil, nil, &sandbox.Error{Op: "read Cloudflare terminal", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
		}
		if kind == websocket.BinaryMessage {
			return reader, nil, nil
		}
		var event execEvent
		if err := json.NewDecoder(reader).Decode(&event); err != nil || event.Type != "exit" || event.Result.ExitCode == nil {
			return nil, nil, &sandbox.Error{Op: "decode Cloudflare terminal event", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
		}
		return nil, event.Result.ExitCode, nil
	}
	send := func(p []byte) error { return conn.WriteMessage(websocket.BinaryMessage, p) }
	return &Terminal{terminalIO: execwire.NewTerminal(conn, next, send, "resize Cloudflare terminal", 64<<10), ref: ref}, nil
}
func (t *Terminal) Ref() sandbox.CommandRef { return t.ref }
func (c *Client) connectWebSocket(ctx context.Context, target route, op string) (*websocket.Conn, error) {
	endpoint := c.endpoint + "/v1" + target.Path
	request, err := httpwire.Request(ctx, http.MethodGet, endpoint, op, nil, httpwire.RequestHeaders{Authenticate: c.auth})
	if err != nil {
		return nil, err
	}
	conn, resp, err := c.ws.DialContext(ctx, httpwire.WebSocketURL(endpoint), request.Header)
	if err != nil {
		if resp == nil {
			return nil, httpwire.HandshakeError(nil, op, sandbox.NotDispatched, err)
		}
		defer resp.Body.Close()
		failure := bridgeResponseError(resp, op, false)
		failure.Outcome, failure.Cause = sandbox.Rejected, err
		if resp.StatusCode == http.StatusConflict && failure.Kind == sandbox.ErrConflict {
			failure.Kind = sandbox.ErrState
		}
		return nil, failure
	}
	conn.SetReadLimit(256 << 10)
	return conn, nil
}
