package cloudflare

import (
	"context"
	"io"
	"sync"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
)

var _ sandbox.ProcessOpener = (*Client)(nil)

func (c *Client) OpenProcess(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	const op = "open Cloudflare process"
	target := c.requireRoute(ctx, sandboxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Append("/process"), "process")
	if target.Err != nil {
		return nil, target.Err
	}
	conn, err := c.connectWebSocket(ctx, target, op)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if err := conn.WriteJSON(struct {
		Type    string          `json:"type"`
		Command sandbox.Command `json:"command"`
	}{"open", cmd}); err != nil {
		_ = conn.Close()
		return nil, processError(err)
	}
	var ready execEvent
	if err := conn.ReadJSON(&ready); err != nil || ready.Type != "started" {
		_ = conn.Close()
		return nil, processError(err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})
	var writes sync.Mutex
	send := func(frame execEvent) error {
		writes.Lock()
		defer writes.Unlock()
		if err := conn.WriteJSON(frame); err != nil {
			return processError(err)
		}
		return nil
	}
	return execwire.NewProcess(ctx, conn.Close, func(data []byte) error { return send(execEvent{Type: "stdin", Data: data}) }, func() error {
		return send(execEvent{Type: "stdin_close"})
	}, func(stdout, stderr io.Writer) (sandbox.Result, error) {
		ack := false
		return execwire.Read(func(value any) error {
			event := value.(*execEvent)
			if ack {
				if err := send(execEvent{Type: "output_ack"}); err != nil {
					return err
				}
			}
			if err := conn.ReadJSON(event); err != nil {
				return err
			}
			ack = event.Type == "stdout" || event.Type == "stderr"
			return nil
		}, func(event execEvent) (execwire.Frame, error) {
			return execwire.Frame{Type: event.Type, Data: event.Data, Result: event.Result}, nil
		}, stdout, stderr, func(_ bool, err error) error { return processError(err) })
	}), nil
}
func processError(err error) error {
	return &sandbox.Error{Op: "stream Cloudflare process", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
}
