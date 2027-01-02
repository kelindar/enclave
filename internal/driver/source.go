package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
)

// Driver is the contract common to every supported adapter. Reattachment,
// PTYs and header replacement remain optional backend capabilities.
type Driver interface {
	Provider
	Streamer
	ProcessOpener
}

// WarnIdleTimeout preserves the fallback for drivers without idle control.
func (o CreateOptions) WarnIdleTimeout(ctx context.Context) {
	if o.IdleTimeout > 0 {
		slog.WarnContext(ctx, "sandbox idle timeout unsupported, keeping provider defaults", "timeout", o.IdleTimeout)
	}
}

// Source encapsulates an adapter and its creation policy.
type Source struct {
	provider Driver
	err      error
	create   func(context.Context, CreateOptions) (SandboxRef, error)
}

// New applies the driver options before constructing a client.
func New[T any, O ~func(*T)](name string, cfg T, opts []O, connect func(T) Source) Source {
	for _, apply := range opts {
		if apply == nil {
			return Source{err: Invalid("nil " + name + " option")}
		}
		apply(&cfg)
	}
	return connect(cfg)
}

// Configure binds a driver to its optional per-call creation policy.
func Configure(p Driver, err error, create func(context.Context, CreateOptions) (SandboxRef, error)) Source {
	return Source{provider: p, err: err, create: create}
}

// Template is an opaque, provider-specific source. Only checkpoints need a source name.
type Template struct{ provider, source, id string }

// NewTemplate binds a selection to the driver that can interpret it.
func NewTemplate(provider, source, id string) Template {
	return Template{provider, source, id}
}

// Select distinguishes an omitted template from an explicit empty ID.
func (o CreateOptions) Select(provider string, fallback Template) (source, id string, err error) {
	t := cmp.Or(o.Template, fallback)
	if t == (Template{}) {
		return "", "", nil
	}
	if t.provider != provider || t.id == "" {
		return "", "", Invalid("invalid template for " + provider)
	}
	return t.source, t.id, nil
}

// Binding lets the agent runner use the same adapter without exposing it in the SDK.
type Binding struct{ provider Driver }

func (b Binding) adapter() Driver                       { return b.provider }
func ProviderOf(b interface{ adapter() Driver }) Driver { return b.adapter() }

func Bind(s Source) (Binding, error) {
	if s.err != nil {
		return Binding{}, s.err
	}
	if s.provider == nil {
		return Binding{}, Invalid("configure provider")
	}
	return Binding{s.provider}, nil
}

func Create(ctx context.Context, s Source, name string) (SandboxRef, error) {
	return Provision(ctx, s, CreateOptions{RequestID: name})
}

// Provision supplies a fresh destination before invoking the driver's creation policy.
func Provision(ctx context.Context, s Source, opts CreateOptions) (SandboxRef, error) {
	if opts.RequestID == "" {
		var id [12]byte
		rand.Read(id[:])
		opts.RequestID = "enclave-" + hex.EncodeToString(id[:])
	}
	if s.create != nil {
		return s.create(ctx, opts)
	}
	if opts.Template != (Template{}) {
		return SandboxRef{}, Unsupported("create from template")
	}
	return s.provider.Create(ctx, opts)
}
