package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
)

// Sandbox binds a provider to a remote workspace. It owns no local resources.
// Save Ref for reconnection. Only Delete destroys the remote workspace.
type Sandbox struct {
	provider Provider
	ref      SandboxRef
}

// New creates a workspace. Supply a saved RequestID for Sprites and Cloudflare.
// On failure a non-nil handle may contain a partial reference for recovery.
func New(ctx context.Context, provider Provider, opts CreateOptions) (*Sandbox, error) {
	if provider == nil {
		return nil, ErrInvalid
	}
	ref, err := provider.Create(ctx, opts)
	if err != nil && ref == (SandboxRef{}) {
		return nil, err
	}
	return &Sandbox{provider, ref}, err
}

// Open checks the reference with the provider without creating a workspace.
func Open(ctx context.Context, provider Provider, ref SandboxRef) (*Sandbox, error) {
	if provider == nil || ref.ID == "" {
		return nil, ErrInvalid
	}
	if _, err := provider.Status(ctx, ref); err != nil {
		return nil, err
	}
	return &Sandbox{provider, ref}, nil
}

// Ref returns a serializable reference.
func (b *Sandbox) Ref() SandboxRef { return b.ref }

// Delete destroys the remote workspace.
func (b *Sandbox) Delete(ctx context.Context) error { return b.provider.Delete(ctx, b.ref) }

// Exec runs an argument vector directly. Inspect Result for status and truncation.
func (b *Sandbox) Exec(ctx context.Context, cmd Command) (Result, error) {
	return b.provider.Exec(ctx, b.ref, cmd)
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

// Stream runs a trusted shell command with separate output sinks.
func (b *Sandbox) Stream(ctx context.Context, script string, stdout, stderr io.Writer) error {
	stream, ok := b.provider.(Streamer)
	if !ok {
		return ErrUnsupported
	}
	return commandError(stream.ExecStream(ctx, b.ref, Command{Argv: []string{"sh", "-c", script}}, stdout, stderr))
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

// Read loads a file into memory. Use Provider.ReadFile for large files.
func (b *Sandbox) Read(ctx context.Context, path string) ([]byte, error) {
	var buf bytes.Buffer
	if err := b.provider.ReadFile(ctx, b.ref, path, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Write uploads data synchronously.
func (b *Sandbox) Write(ctx context.Context, path string, data []byte) error {
	return b.provider.WriteFile(ctx, b.ref, path, bytes.NewReader(data))
}
