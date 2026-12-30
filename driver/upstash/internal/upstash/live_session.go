package upstash

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

type sessionFrame struct {
	Type string `json:"type"`
	Data []byte `json:"data,omitempty"`
	Code *int   `json:"code,omitempty"`
	PID  int    `json:"pid,omitempty"`
}

type sessionStart struct {
	Type string   `json:"type"`
	Argv []string `json:"argv"`
	CWD  string   `json:"cwd,omitempty"`
	Env  []string `json:"env,omitempty"`
	TTY  bool     `json:"tty,omitempty"`
}

type terminalIO = execwire.Terminal

// Terminal is a connection-owned Upstash PTY. Close ends its process.
type Terminal struct{ *terminalIO }

var _ sandbox.Terminal = (*Terminal)(nil)
var _ sandbox.Streamer = (*Client)(nil)
var _ sandbox.TerminalOpener = (*Client)(nil)
var _ sandbox.ProcessOpener = (*Client)(nil)

// OpenProcess starts a non-PTY command with stdin open and separate outputs.
func (c *Client) OpenProcess(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	conn, err := c.openSession(ctx, ref, cmd, false)
	if err != nil {
		return nil, err
	}
	return execwire.NewProcess(ctx, conn.Close, func(data []byte) error {
		if err := conn.WriteJSON(sessionFrame{Type: "stdin", Data: data}); err != nil {
			return sessionError(err)
		}
		return nil
	}, func() error {
		if err := conn.WriteJSON(sessionFrame{Type: "stdin_close"}); err != nil {
			return sessionError(err)
		}
		return nil
	}, func(stdout, stderr io.Writer) (sandbox.Result, error) {
		return readSessionOutput(conn, stdout, stderr)
	}), nil
}

func (c *Client) OpenTerminal(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Terminal, error) {
	conn, err := c.openSession(ctx, ref, cmd, true)
	if err != nil {
		return nil, err
	}
	var reader bytes.Reader
	next := func() (io.Reader, *int, error) {
		var frame sessionFrame
		if err := conn.ReadJSON(&frame); err != nil {
			return nil, nil, sessionError(err)
		}
		switch frame.Type {
		case "stdout", "stderr":
			reader.Reset(frame.Data)
			return &reader, nil, nil
		case "exit":
			if frame.Code != nil {
				return nil, frame.Code, nil
			}
		}
		return nil, nil, sessionError(nil)
	}
	send := func(p []byte) error { return conn.WriteJSON(sessionFrame{Type: "stdin", Data: p}) }
	return &Terminal{execwire.NewTerminal(conn, next, send, "resize Upstash terminal", 64<<10)}, nil
}

func (c *Client) openSession(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, tty bool) (*websocket.Conn, error) {
	target := boxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Append("/exec-session")
	if target.Err != nil {
		return nil, target.Err
	}
	var cwd string
	if cmd.Dir != "" {
		var err error
		cwd, err = resolvePath(cmd.Dir)
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dialer := &c.wsDialer
	endpoint := httpwire.WebSocketURL(c.baseURL) + target.Path
	conn, resp, err := dialer.DialContext(ctx, endpoint, http.Header{"X-Box-Api-Key": {c.apiKey}})
	if err != nil {
		failure := httpwire.HandshakeError(resp, "connect Upstash live session", sandbox.NotDispatched, err)
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			failure.Kind = sandbox.ErrRateLimit
		}
		return nil, failure
	}
	conn.SetReadLimit(1 << 20)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var env []string
	for _, key := range slices.Sorted(maps.Keys(cmd.Env)) {
		env = append(env, key+"="+cmd.Env[key])
	}
	if err := conn.WriteJSON(sessionStart{Type: "start", Argv: cmd.Argv, CWD: cwd, Env: env, TTY: tty}); err != nil {
		conn.Close()
		return nil, sessionError(err)
	}
	var frame sessionFrame
	if err := conn.ReadJSON(&frame); err != nil || frame.Type != "started" || frame.PID <= 0 {
		conn.Close()
		return nil, sessionError(err)
	}
	return conn, nil
}

// ExecStream uses distinct WebSocket frames for output and exit status. A
// writer failure closes the local connection and returns any observed state.
func (c *Client) ExecStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	conn, err := c.openSession(ctx, ref, cmd, false)
	if err != nil {
		return sandbox.Result{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := conn.WriteJSON(sessionFrame{Type: "stdin_close"}); err != nil {
		return sandbox.Result{}, sessionError(err)
	}
	return readSessionOutput(conn, stdout, stderr)
}

func readSessionOutput(conn interface{ ReadJSON(any) error }, stdout, stderr io.Writer) (sandbox.Result, error) {
	return execwire.Read(conn.ReadJSON, func(f sessionFrame) (execwire.Frame, error) {
		return execwire.Frame{Type: f.Type, Data: f.Data, Result: sandbox.Result{ExitCode: f.Code}}, nil
	}, stdout, stderr, func(_ bool, err error) error { return sessionError(err) })
}

func sessionError(err error) error {
	return &sandbox.Error{Op: "stream Upstash live session", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
}
