package sprites

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

// TerminalOptions controls the initial PTY dimensions. Resize can be used
// after OpenTerminal or AttachTerminal as well.
type TerminalOptions struct {
	Rows uint16
	Cols uint16
}

// SessionTerminal exposes the provider ID once session_info arrives. Persist
// the ID to use it with AttachTerminal.
type SessionTerminal interface {
	sandbox.Terminal
	SessionID() string
}

var _ sandbox.TerminalOpener = (*Client)(nil)
var _ sandbox.TerminalAttacher = (*Client)(nil)
var _ sandbox.ProcessOpener = (*Client)(nil)
var _ sandbox.ProcessAttacher = (*Client)(nil)

// OpenProcess opens the non-TTY exec stream with stdin enabled.
func (c *Client) OpenProcess(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	const op = "open Sprite process"
	target := (route{Path: "/exec", Err: validateRef(ref)}).Check(sandbox.ValidateCommand(cmd))
	if target.Err == nil {
		query := execQuery(cmd, false)
		query.Set("stdin", "true")
		target = target.WithQuery(query)
	}
	return c.openProcess(ctx, ref, target, op)
}

// AttachProcess reconnects to a surviving non-PTY exec session. It does not
// start a command. Output replay follows the provider's native policy.
func (c *Client) AttachProcess(ctx context.Context, ref sandbox.CommandRef) (sandbox.Process, error) {
	const op = "attach Sprite process"
	return c.openProcess(ctx, ref.Sandbox, resourceRoute(ref.Sandbox, "/exec/", ref.ID, op), op)
}

type process struct {
	*execwire.Process
	mu  sync.Mutex
	ref sandbox.CommandRef
}

func (p *process) Ref() sandbox.CommandRef { p.mu.Lock(); defer p.mu.Unlock(); return p.ref }

func (c *Client) openProcess(ctx context.Context, ref sandbox.SandboxRef, target route, op string) (sandbox.Process, error) {
	ctx = cmp.Or(ctx, context.Background())
	conn, err := c.dialExec(ctx, ref, target, op)
	if err != nil {
		return nil, err
	}
	p := &process{ref: sandbox.CommandRef{Sandbox: ref}}
	p.Process = execwire.NewProcess(ctx, func() error { return closeExec(conn) }, func(data []byte) error {
		frame := make([]byte, len(data)+1)
		copy(frame[1:], data)
		if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			return terminalWireError(op, err)
		}
		return nil
	}, func() error {
		if err := conn.WriteMessage(websocket.BinaryMessage, []byte{4}); err != nil {
			return terminalWireError(op, err)
		}
		return nil
	}, func(stdout, stderr io.Writer) (sandbox.Result, error) {
		return readExecMessagesWithSession(conn, stdout, stderr, func(id string) { p.mu.Lock(); p.ref.ID = id; p.mu.Unlock() })
	})
	return p, nil
}

// OpenTerminal starts a TTY command over WebSocket. After the connection
// closes, Fly's session policy determines whether the process survives.
func (c *Client) OpenTerminal(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Terminal, error) {
	return c.OpenTerminalWithOptions(ctx, ref, cmd, TerminalOptions{})
}

// OpenTerminalWithOptions is OpenTerminal with initial PTY dimensions.
func (c *Client) OpenTerminalWithOptions(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, opts TerminalOptions) (sandbox.Terminal, error) {
	const op = "open Sprite terminal"
	target := execRoute(ref, cmd, true).RejectIf((opts.Rows == 0) != (opts.Cols == 0), op, "")
	terminal, err := c.openExecTerminal(ctx, ref, target, op)
	if err != nil {
		return nil, err
	}
	if opts.Rows != 0 {
		if err := terminal.Resize(opts.Cols, opts.Rows); err != nil {
			_ = terminal.Close()
			return nil, err
		}
	}
	return terminal, nil
}

// AttachTerminal reattaches by provider session ID. Missing and expired
// sessions return a provider error.
func (c *Client) AttachTerminal(ctx context.Context, command sandbox.CommandRef) (sandbox.Terminal, error) {
	const op = "attach Sprite terminal"
	target := resourceRoute(command.Sandbox, "/exec/", command.ID, op)
	return execwire.AsTerminal(c.openExecTerminal(ctx, command.Sandbox, target, op))
}

func (c *Client) dialExec(ctx context.Context, ref sandbox.SandboxRef, target route, op string) (*websocket.Conn, error) {
	target = c.verifyRoute(ctx, ref, target, op)
	if target.Err != nil {
		return nil, target.Err
	}
	endpoint := httpwire.WebSocketURL(c.endpoint) + target.Path
	req, err := httpwire.Request(ctx, http.MethodGet, endpoint, op, nil, httpwire.RequestHeaders{BearerToken: c.token, Authenticate: c.auth})
	if err != nil {
		return nil, err
	}
	conn, resp, err := c.wsDialer.DialContext(ctx, endpoint, req.Header)
	if err != nil {
		return nil, terminalDialError(resp, err)
	}
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	conn.SetReadLimit(4 << 20)
	return conn, nil
}

func (c *Client) openExecTerminal(ctx context.Context, ref sandbox.SandboxRef, target route, op string) (*terminal, error) {
	ctx = cmp.Or(ctx, context.Background())
	conn, err := c.dialExec(ctx, ref, target, op)
	if err != nil {
		return nil, err
	}
	t := &terminal{conn: conn}
	t.stop = context.AfterFunc(ctx, func() {
		t.fail(ctx.Err())
		_ = conn.Close()
	})
	var output bytes.Reader
	t.Terminal = execwire.NewTerminal(conn, func() (io.Reader, *int, error) {
		return t.next(ctx, &output)
	}, func(p []byte) error {
		if err := conn.WriteMessage(websocket.BinaryMessage, p); err != nil {
			return terminalWireError("write Sprite terminal", err)
		}
		return nil
	}, "resize Sprite terminal", math.MaxInt)
	return t, nil
}

func terminalDialError(resp *http.Response, cause error) error {
	failure := httpwire.HandshakeError(resp, "open Sprite command", sandbox.Unknown, cause)
	if resp == nil {
		return failure
	}
	failure.RequestID = responseRequestID(resp)
	failure.Kind = httpwire.StatusKind(resp.StatusCode, failure.Kind)
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict:
		failure.Outcome = sandbox.Rejected
	case http.StatusNotImplemented:
		failure.Kind = sandbox.ErrUnsupported
	}
	return failure
}

type terminal struct {
	*execwire.Terminal
	conn      *websocket.Conn
	stop      func() bool
	mu        sync.Mutex
	sessionID string
	closed    bool
	readErr   error
}

var _ SessionTerminal = (*terminal)(nil)

func (t *terminal) next(ctx context.Context, output *bytes.Reader) (io.Reader, *int, error) {
	if err := t.stateError(); err != nil {
		return nil, nil, err
	}
	for {
		kind, data, err := t.conn.ReadMessage()
		if err != nil {
			return nil, nil, t.fail(cmp.Or(ctx.Err(), terminalWireError("read Sprite terminal", err)))
		}
		if kind == websocket.BinaryMessage {
			output.Reset(data)
			return output, nil, nil
		}
		exit, err := t.handleText(data)
		if err != nil {
			return nil, nil, t.fail(err)
		}
		if exit != nil {
			t.stop()
			_ = t.conn.Close()
			return nil, exit, nil
		}
	}
}

func (t *terminal) Write(p []byte) (int, error) {
	if len(p) != 0 {
		if err := t.stateError(); err != nil {
			return 0, err
		}
	}
	return t.Terminal.Write(p)
}

func (t *terminal) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return t.Terminal.Resize(cols, rows)
	}
	if err := t.stateError(); err != nil {
		return err
	}
	if err := t.Terminal.Resize(cols, rows); err != nil {
		return terminalWireError("resize Sprite terminal", err)
	}
	return nil
}

func (t *terminal) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()
	t.stop()
	return closeExec(t.conn)
}

func closeExec(conn *websocket.Conn) error {
	deadline := time.Now().Add(websocketCloseTimeout)
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline)
	return conn.Close()
}

func (t *terminal) SessionID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessionID
}

func (t *terminal) handleText(data []byte) (*int, error) {
	var message struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
		ExitCode  *int   `json:"exit_code"`
		Error     string `json:"error"`
	}
	// Unknown control text is metadata, not output.
	if err := json.Unmarshal(data, &message); err != nil {
		return nil, nil
	}
	if message.SessionID != "" {
		t.mu.Lock()
		t.sessionID = message.SessionID
		t.mu.Unlock()
	}
	switch message.Type {
	case "exit":
		if message.ExitCode == nil {
			return nil, execStreamError(nil)
		}
		return message.ExitCode, nil
	case "error":
		return nil, terminalWireError("read Sprite terminal", errors.New(cmp.Or(message.Error, "Sprite terminal failed")))
	default:
		return nil, nil
	}
}

func (t *terminal) fail(err error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return io.ErrClosedPipe
	}
	t.readErr = err
	return err
}

func (t *terminal) stateError() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readErr != nil {
		return t.readErr
	}
	if _, exited := t.ExitCode(); exited {
		return io.EOF
	}
	if t.closed {
		return io.ErrClosedPipe
	}
	return nil
}

func terminalWireError(op string, cause error) error {
	return &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: cause}
}

const websocketCloseTimeout = time.Second

// ExecStream uses WebSocket message boundaries to keep arbitrary command
// output separate from stderr and provider-issued exit status.
func (c *Client) ExecStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	ctx = cmp.Or(ctx, context.Background())
	conn, err := c.dialExec(ctx, ref, execRoute(ref, cmd, false), "exec Sprite")
	if err != nil {
		return sandbox.Result{}, err
	}
	defer closeExec(conn)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	return readExecMessagesWithSession(conn, stdout, stderr, nil)
}

func readExecMessagesWithSession(conn interface {
	NextReader() (int, io.Reader, error)
}, stdout, stderr io.Writer, observe func(string)) (sandbox.Result, error) {
	outputs := [2]io.Writer{cmp.Or(stdout, io.Discard), cmp.Or(stderr, io.Discard)}
	for {
		kind, body, err := conn.NextReader()
		if err != nil {
			return sandbox.Result{}, execStreamError(err)
		}
		switch kind {
		case websocket.BinaryMessage:
			var tag [1]byte
			if _, err := io.ReadFull(body, tag[:]); err != nil {
				return sandbox.Result{}, execStreamError(err)
			}
			switch tag[0] {
			case 1, 2:
				if _, err := io.Copy(outputs[tag[0]-1], body); err != nil {
					return sandbox.Result{}, execStreamError(err)
				}
			case 3:
				var payload [2]byte
				n, err := io.ReadFull(body, payload[:])
				if n != 1 || !errors.Is(err, io.ErrUnexpectedEOF) {
					return sandbox.Result{}, execStreamError(err)
				}
				return sandbox.Result{ExitCode: new(int(payload[0]))}, nil
			default:
				return sandbox.Result{}, execStreamError(nil)
			}
		case websocket.TextMessage:
			var frame struct {
				Type      string `json:"type"`
				ExitCode  *int   `json:"exit_code"`
				Code      *int   `json:"code"`
				SessionID string `json:"session_id"`
				TTY       bool   `json:"tty"`
			}
			text, err := io.ReadAll(io.LimitReader(body, (16<<10)+1))
			if err != nil || len(text) > 16<<10 {
				return sandbox.Result{}, execStreamError(err)
			}
			if bytes.HasPrefix(text, []byte("control:")) {
				text = bytes.TrimPrefix(text, []byte("control:"))
				if json.Unmarshal(text, &frame) != nil {
					continue
				}
			}
			if err := json.Unmarshal(text, &frame); err != nil {
				return sandbox.Result{}, execStreamError(err)
			}
			switch frame.Type {
			case "session_info":
				if frame.TTY {
					return sandbox.Result{}, execStreamError(nil)
				}
				if observe != nil && frame.SessionID != "" {
					observe(frame.SessionID)
				}
			case "exit":
				code := cmp.Or(frame.ExitCode, frame.Code)
				if code == nil {
					return sandbox.Result{}, execStreamError(nil)
				}
				return sandbox.Result{ExitCode: code}, nil
			case "error":
				return sandbox.Result{}, execStreamError(nil)
			}
		}
	}
}

func execStreamError(cause error) error {
	return terminalWireError("read Sprite exec stream", cause)
}
