package enclave

import (
	"context"
	"io"
	"strings"

	driver "github.com/kelindar/enclave/internal/driver"
)

// Process is a live command or terminal. Drain both outputs concurrently before
// Wait. For a PTY, Stdout contains merged output and closing Stdin disconnects
// the entire terminal. Otherwise closing Stdin signals EOF to the command.
type Process struct {
	Stdin          io.WriteCloser
	Stdout, Stderr io.Reader
	conn           io.Closer
}

func process(p driver.Process, err error) (*Process, error) {
	if err != nil {
		return nil, err
	}
	return &Process{Stdin: p.Stdin(), Stdout: p.Stdout(), Stderr: p.Stderr(), conn: p}, nil
}

func terminal(t driver.Terminal, err error) (*Process, error) {
	if err != nil {
		return nil, err
	}
	return &Process{Stdin: t, Stdout: t, Stderr: strings.NewReader(""), conn: t}, nil
}

// ID is empty until a provider supplies a reattachment identifier.
func (p *Process) ID() string {
	switch c := p.conn.(type) {
	case interface{ Ref() driver.CommandRef }:
		return c.Ref().ID
	case interface{ SessionID() string }:
		return c.SessionID()
	default:
		return ""
	}
}

// Resize changes the dimensions of a PTY.
func (p *Process) Resize(cols, rows uint16) error {
	if t, ok := p.conn.(driver.Terminal); ok {
		return t.Resize(cols, rows)
	}
	return driver.Unsupported("resize process without terminal")
}

// Wait reports the observed exit. Read terminal output through EOF first.
func (p *Process) Wait() (Result, error) {
	if t, ok := p.conn.(driver.Terminal); ok {
		code, known := t.ExitCode()
		if !known {
			return Result{}, &Error{Op: "terminal exit status", Kind: driver.ErrUnknown, Outcome: driver.Unknown}
		}
		return Result{ExitCode: &code}, nil
	}
	return p.conn.(driver.Process).Wait()
}

// Close disconnects the local streams. Remote work may continue.
func (p *Process) Close() error { return p.conn.Close() }

// Start runs a direct command with separate stdin, stdout and stderr.
func (b *Sandbox) Start(ctx context.Context, cmd Command) (*Process, error) {
	if cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, driver.Invalid("output writers require Exec")
	}
	return process(driver.ProviderOf(b).OpenProcess(ctx, b.ref, cmd.command()))
}

// Attach reconnects to a process in this sandbox.
func (b *Sandbox) Attach(ctx context.Context, id string) (*Process, error) {
	p, ok := driver.ProviderOf(b).(driver.ProcessAttacher)
	if !ok {
		return nil, driver.Unsupported("attach process")
	}
	return process(p.AttachProcess(ctx, driver.CommandRef{Sandbox: b.ref, ID: id}))
}

// Terminal starts an interactive command where supported.
func (b *Sandbox) Terminal(ctx context.Context, cmd Command) (*Process, error) {
	if cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, driver.Invalid("output writers require Exec")
	}
	p, ok := driver.ProviderOf(b).(driver.TerminalOpener)
	if !ok {
		return nil, driver.Unsupported("open terminal")
	}
	return terminal(p.OpenTerminal(ctx, b.ref, cmd.command()))
}

// AttachTerminal reconnects to a terminal in this sandbox.
func (b *Sandbox) AttachTerminal(ctx context.Context, id string) (*Process, error) {
	p, ok := driver.ProviderOf(b).(driver.TerminalAttacher)
	if !ok {
		return nil, driver.Unsupported("attach terminal")
	}
	return terminal(p.AttachTerminal(ctx, driver.CommandRef{Sandbox: b.ref, ID: id}))
}
