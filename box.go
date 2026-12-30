// Package enclave runs commands and agents in remote Linux sandboxes.
package enclave

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	driver "github.com/kelindar/enclave/internal/driver"
)

// Provider is an opaque connection configuration from a provider package.
type Provider = driver.Source
type binding = driver.Binding

// Sandbox binds a remote workspace to its provider. Save Ref for recovery.
// It owns no local resources. Delete and Cleanup destroy the remote workspace.
type Sandbox struct {
	binding
	ref Ref
}

// New creates a workspace. Supply one fresh, saved name for durable recovery.
// On failure a non-nil handle may contain a partial reference.
func New(ctx context.Context, p Provider, names ...string) (*Sandbox, error) {
	var name string
	switch len(names) {
	case 0:
	case 1:
		name = names[0]
		if name == "" {
			return nil, driver.Invalid("empty recovery name")
		}
	default:
		return nil, driver.Invalid("multiple recovery names")
	}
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
		return nil, driver.Invalid("open sandbox")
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

// Cleanup deletes a disposable workspace with a fresh 30-second timeout,
// even if ctx was canceled. It joins any deletion failure with the named
// return error. After New succeeds, use defer box.Cleanup(ctx, &err).
func (b *Sandbox) Cleanup(ctx context.Context, err *error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if failure := b.Delete(ctx); failure != nil {
		*err = errors.Join(*err, failure)
	}
}

// Exec runs an argument vector directly. Inspect Result for status and truncation.
func (b *Sandbox) Exec(ctx context.Context, cmd Command) (Result, error) {
	p := driver.ProviderOf(b)
	if cmd.Stdout != nil || cmd.Stderr != nil {
		return p.ExecStream(ctx, b.ref, cmd.command(), cmp.Or(cmd.Stdout, io.Discard), cmp.Or(cmd.Stderr, io.Discard))
	}
	return p.Exec(ctx, b.ref, cmd.command())
}

// Run executes a trusted shell command and returns captured stdout, even on
// failure. Use Exec for untrusted arguments, stderr or detailed exit status.
func (b *Sandbox) Run(ctx context.Context, script string) ([]byte, error) {
	result, err := b.Exec(ctx, Command{Argv: []string{"sh", "-c", script}})
	if err == nil && result.StdoutTruncated {
		err = &Error{Op: "capture stdout", Kind: io.ErrShortBuffer, Outcome: driver.Confirmed}
	}
	return result.Stdout, commandError(result, err)
}

func commandError(result Result, err error) error {
	switch {
	case err != nil:
		return err
	case result.ExitCode == nil:
		return &Error{Op: "command exit status", Kind: driver.ErrUnknown, Outcome: driver.Unknown}
	case *result.ExitCode != 0:
		return &Error{Op: fmt.Sprintf("command exited with status %d", *result.ExitCode), Kind: driver.ErrExit, Outcome: driver.Confirmed}
	default:
		return nil
	}
}

// Read loads a file into memory. Use File for large files.
func (b *Sandbox) Read(ctx context.Context, path string) ([]byte, error) {
	var buf bytes.Buffer
	if err := b.File(path).Read(ctx, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Write uploads data synchronously.
func (b *Sandbox) Write(ctx context.Context, path string, data []byte) error {
	return b.File(path).Write(ctx, bytes.NewReader(data))
}

// Status queries the current state without resuming the sandbox.
func (b *Sandbox) Status(ctx context.Context) (Status, error) {
	return driver.ProviderOf(b).Status(ctx, b.ref)
}

// File selects a remote path for streaming transfers. No open or close is required.
func (b *Sandbox) File(path string) File { return File{b, path} }

// File streams data without buffering the entire file in memory.
type File struct {
	box  *Sandbox
	path string
}

// Write uploads src synchronously. Failure may leave a partial file.
func (f File) Write(ctx context.Context, src io.Reader) error {
	return driver.ProviderOf(f.box).WriteFile(ctx, f.box.ref, f.path, src)
}

// Read copies the file to dst synchronously.
func (f File) Read(ctx context.Context, dst io.Writer) error {
	return driver.ProviderOf(f.box).ReadFile(ctx, f.box.ref, f.path, dst)
}
