// Package enclave runs commands and agents in remote Linux sandboxes.
package enclave

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	driver "github.com/kelindar/enclave/internal/driver"
)

// Provider is an opaque connection configuration from a provider package.
type Provider = driver.Source

// Template selects a prepared environment supplied by a provider package.
type Template = driver.Template

type binding = driver.Binding

// Sandbox binds a remote workspace to its provider. Save Ref for recovery.
// Use the returned pointer to share a handle. Do not copy it.
type Sandbox struct {
	binding
	ref Ref

	mu            sync.Mutex
	deleteOnClose bool
	closeErr      error
}

type options struct {
	driver.CreateOptions
	deleteOnClose *bool
}

// Option configures a sandbox handle.
type Option func(*options) error

// WithTemplate selects a prepared environment for this Create only.
// It overrides the provider's default template and cannot be used with Open.
func WithTemplate(template Template) Option {
	return func(o *options) error {
		if o.Template != (Template{}) || template == (Template{}) {
			return driver.Invalid("expected one template")
		}
		o.Template = template
		return nil
	}
}

// WithName gives Create a fresh recovery name. Named workspaces survive Close by default.
func WithName(name string) Option {
	return func(o *options) error {
		if name == "" || o.RequestID != "" {
			return driver.Invalid("expected one nonempty recovery name")
		}
		o.RequestID = name
		return nil
	}
}

// WithSandboxIdleTimeout asks Create to set the provider's native idle timeout.
// Zero keeps the default. Unsupported providers log a warning and continue.
// The provider defines inactivity and may suspend the sandbox without deleting it.
func WithSandboxIdleTimeout(timeout time.Duration) Option {
	return func(o *options) error {
		if timeout < 0 {
			return driver.Invalid("negative sandbox idle timeout")
		}
		o.IdleTimeout = timeout
		return nil
	}
}

// WithDeleteOnClose overrides whether Close destroys the remote workspace.
func WithDeleteOnClose(enabled bool) Option {
	return func(o *options) error {
		o.deleteOnClose = &enabled
		return nil
	}
}

func configure(opts []Option) (options, error) {
	var o options
	for _, apply := range opts {
		if apply == nil {
			return o, driver.Invalid("nil sandbox option")
		}
		if err := apply(&o); err != nil {
			return o, err
		}
	}
	return o, nil
}

// Create provisions a temporary workspace. Defer Close after success.
// WithName makes it durable by default. On error a non-nil handle may
// contain a partial reference for recovery and never deletes on Close.
func Create(ctx context.Context, p Provider, opts ...Option) (*Sandbox, error) {
	o, err := configure(opts)
	if err != nil {
		return nil, err
	}
	conn, err := driver.Bind(p)
	if err != nil {
		return nil, err
	}
	ref, err := driver.Provision(ctx, p, o.CreateOptions)
	if err != nil && ref == (Ref{}) {
		return nil, err
	}
	remove := o.RequestID == ""
	if o.deleteOnClose != nil {
		remove = *o.deleteOnClose
	}
	return &Sandbox{binding: conn, ref: ref, deleteOnClose: err == nil && remove}, err
}

// Open checks a saved reference without creating or resuming a workspace.
// Close preserves the workspace unless WithDeleteOnClose(true) is supplied.
func Open(ctx context.Context, p Provider, ref Ref, opts ...Option) (*Sandbox, error) {
	o, err := configure(opts)
	if err != nil {
		return nil, err
	}
	if ref.ID == "" || o.RequestID != "" {
		return nil, driver.Invalid("open requires a saved reference, not a name")
	}
	if o.Template != (Template{}) {
		return nil, driver.Invalid("template requires Create")
	}
	if o.IdleTimeout != 0 {
		return nil, driver.Invalid("sandbox idle timeout requires Create")
	}
	conn, err := driver.Bind(p)
	if err != nil {
		return nil, err
	}
	box := &Sandbox{binding: conn, ref: ref, deleteOnClose: o.deleteOnClose != nil && *o.deleteOnClose}
	if _, err := box.Status(ctx); err != nil {
		return nil, err
	}
	return box, nil
}

// Ref returns a serializable reference.
func (b *Sandbox) Ref() Ref { return b.ref }

// Close deletes a temporary sandbox once, with an independent 30-second timeout.
// Repeated calls return the same result. Close is a no-op for durable handles.
func (b *Sandbox) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deleteOnClose {
		b.deleteOnClose = false
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		b.closeErr = driver.ProviderOf(b).Delete(ctx, b.ref)
	}
	return b.closeErr
}

// Delete explicitly destroys the workspace and disables automatic deletion,
// even on error. Reconcile uncertain outcomes before retrying.
func (b *Sandbox) Delete(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleteOnClose = false
	return driver.ProviderOf(b).Delete(ctx, b.ref)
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

// Upload streams src to path. Failure may leave a partial file.
func (b *Sandbox) Upload(ctx context.Context, path string, src io.Reader) error {
	return driver.ProviderOf(b).WriteFile(ctx, b.ref, path, src)
}

// Download streams path to dst without buffering the entire file.
func (b *Sandbox) Download(ctx context.Context, path string, dst io.Writer) error {
	return driver.ProviderOf(b).ReadFile(ctx, b.ref, path, dst)
}
