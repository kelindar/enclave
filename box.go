// Package enclave runs commands and agents in remote Linux sandboxes.
package enclave

import (
	"bytes"
	"context"
	"fmt"
	"io"

	driver "github.com/kelindar/enclave/internal/driver"
)

// Provider is an opaque connection configuration from a provider package.
type Provider = driver.Source
type binding = driver.Binding

// Sandbox binds a remote workspace to its provider. Save Ref for recovery.
// It owns no local resources. Only Delete destroys the remote workspace.
type Sandbox struct {
	binding
	ref Ref
}

// New creates a workspace with a fresh recovery name.
func New(ctx context.Context, p Provider) (*Sandbox, error) {
	return Create(ctx, p, "")
}

// Create uses a caller-persisted recovery name. On failure a non-nil handle
// may contain a partial reference. Reconcile it before retrying or deleting.
func Create(ctx context.Context, p Provider, name string) (*Sandbox, error) {
	conn, err := driver.Bind(p)
	if err != nil {
		return nil, err
	}
	ref, err := driver.Create(ctx, p, name)
	if err != nil && ref == (Ref{}) {
		return nil, err
	}
	return &Sandbox{conn, ref}, err
}

// Open checks the saved reference without creating or resuming a workspace.
func Open(ctx context.Context, p Provider, ref Ref) (*Sandbox, error) {
	conn, err := driver.Bind(p)
	if err != nil {
		return nil, err
	}
	if ref.ID == "" {
		return nil, ErrInvalid
	}
	box := &Sandbox{conn, ref}
	if _, err := box.Status(ctx); err != nil {
		return nil, err
	}
	return box, nil
}

// Ref returns a serializable reference.
func (b *Sandbox) Ref() Ref { return b.ref }

// Delete destroys the remote workspace.
func (b *Sandbox) Delete(ctx context.Context) error { return driver.ProviderOf(b).Delete(ctx, b.ref) }

// Exec runs an argument vector directly. Inspect Result for status and truncation.
func (b *Sandbox) Exec(ctx context.Context, cmd Command) (Result, error) {
	return driver.ProviderOf(b).Exec(ctx, b.ref, cmd)
}

// Run executes a trusted shell command and returns captured stdout, even on
// failure. Use Exec for untrusted arguments, stderr or detailed exit status.
func (b *Sandbox) Run(ctx context.Context, script string) ([]byte, error) {
	result, err := b.Exec(ctx, Command{Argv: []string{"sh", "-c", script}})
	if err == nil && result.StdoutTruncated {
		err = io.ErrShortBuffer
	}
	return result.Stdout, commandError(result, err)
}

// Stream runs an argument vector with separate output sinks. Inspect Result for exit status.
func (b *Sandbox) Stream(ctx context.Context, cmd Command, stdout, stderr io.Writer) (Result, error) {
	return driver.ProviderOf(b).ExecStream(ctx, b.ref, cmd, stdout, stderr)
}

func commandError(result Result, err error) error {
	switch {
	case err != nil:
		return err
	case result.ExitCode == nil:
		return &Error{Op: "command exit status", Kind: ErrUnknown, Outcome: Unknown}
	case *result.ExitCode != 0:
		return fmt.Errorf("command exited with status %d", *result.ExitCode)
	default:
		return nil
	}
}

// Read loads a file into memory. Use Download for large files.
func (b *Sandbox) Read(ctx context.Context, path string) ([]byte, error) {
	var buf bytes.Buffer
	if err := b.Download(ctx, path, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Write uploads data synchronously.
func (b *Sandbox) Write(ctx context.Context, path string, data []byte) error {
	return b.Upload(ctx, path, bytes.NewReader(data))
}

// Status queries the current state without resuming the sandbox.
func (b *Sandbox) Status(ctx context.Context) (Status, error) {
	return driver.ProviderOf(b).Status(ctx, b.ref)
}

// Upload streams a file from src.
func (b *Sandbox) Upload(ctx context.Context, path string, src io.Reader) error {
	return driver.ProviderOf(b).WriteFile(ctx, b.ref, path, src)
}

// Download streams a file to dst.
func (b *Sandbox) Download(ctx context.Context, path string, dst io.Writer) error {
	return driver.ProviderOf(b).ReadFile(ctx, b.ref, path, dst)
}

type process = driver.Process

// Process is a live non-PTY command. Drain both outputs before Wait.
type Process struct{ process }

// ID is empty unless the provider has assigned a reattachable ID.
func (p *Process) ID() string {
	if r, ok := p.process.(driver.ReferencedProcess); ok {
		return r.Ref().ID
	}
	return ""
}

// Start runs a direct command with separate stdin, stdout and stderr.
func (b *Sandbox) Start(ctx context.Context, cmd Command) (*Process, error) {
	process, err := driver.ProviderOf(b).OpenProcess(ctx, b.ref, cmd)
	if err != nil {
		return nil, err
	}
	return &Process{process}, nil
}

// Attach reconnects to a process in this sandbox.
func (b *Sandbox) Attach(ctx context.Context, id string) (*Process, error) {
	p, ok := driver.ProviderOf(b).(driver.ProcessAttacher)
	if !ok {
		return nil, ErrUnsupported
	}
	process, err := p.AttachProcess(ctx, driver.CommandRef{Sandbox: b.ref, ID: id})
	if err != nil {
		return nil, err
	}
	return &Process{process}, nil
}

type terminal = driver.Terminal

// Terminal is an interactive terminal with merged output.
type Terminal struct{ terminal }

// ID returns the terminal identifier when the provider supports reattachment.
// The identifier may arrive after the first output.
func (t *Terminal) ID() string {
	switch p := t.terminal.(type) {
	case interface{ Ref() driver.CommandRef }:
		return p.Ref().ID
	case interface{ SessionID() string }:
		return p.SessionID()
	default:
		return ""
	}
}

// Terminal starts an interactive command where supported.
func (b *Sandbox) Terminal(ctx context.Context, cmd Command) (*Terminal, error) {
	p, ok := driver.ProviderOf(b).(driver.TerminalOpener)
	if !ok {
		return nil, ErrUnsupported
	}
	term, err := p.OpenTerminal(ctx, b.ref, cmd)
	if err != nil {
		return nil, err
	}
	return &Terminal{term}, nil
}

// AttachTerminal reconnects to a terminal in this sandbox.
func (b *Sandbox) AttachTerminal(ctx context.Context, id string) (*Terminal, error) {
	p, ok := driver.ProviderOf(b).(driver.TerminalAttacher)
	if !ok {
		return nil, ErrUnsupported
	}
	term, err := p.AttachTerminal(ctx, driver.CommandRef{Sandbox: b.ref, ID: id})
	if err != nil {
		return nil, err
	}
	return &Terminal{term}, nil
}
