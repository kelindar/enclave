package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"time"
)

// Driver is the contract common to every supported adapter. Reattachment,
// PTYs and header replacement remain optional backend capabilities.
type Driver interface {
	Provider
	Streamer
	ProcessOpener
}

// ProvisionOptions applies to one Create call. Name is filled before dispatch.
type ProvisionOptions struct {
	Name        string
	IdleTimeout time.Duration
	Template    Template
}

// WarnIdleTimeout preserves the fallback for drivers without idle control.
func (o ProvisionOptions) WarnIdleTimeout(ctx context.Context) {
	if o.IdleTimeout > 0 {
		slog.WarnContext(ctx, "sandbox idle timeout unsupported, keeping provider defaults", "timeout", o.IdleTimeout)
	}
}

// Source encapsulates an adapter and its creation policy.
type Source struct {
	provider Driver
	err      error
	create   func(context.Context, ProvisionOptions) (SandboxRef, error)
}

// Configure binds a driver to its optional per-call creation policy.
func Configure(p Driver, err error, create func(context.Context, ProvisionOptions) (SandboxRef, error)) Source {
	if create == nil && p != nil {
		create = func(ctx context.Context, o ProvisionOptions) (SandboxRef, error) {
			if o.Template != (Template{}) {
				return SandboxRef{}, Unsupported("create from template")
			}
			o.WarnIdleTimeout(ctx)
			return p.Create(ctx, CreateOptions{RequestID: o.Name})
		}
	}
	return Source{provider: p, err: err, create: create}
}

// Template holds a driver's private, immutable source selection.
type Template struct{ value any }

// NewTemplate wraps a provider-specific selection for one Create call.
func NewTemplate(value any) Template { return Template{value: value} }

// TemplateValue rejects a selection made for a different provider.
func TemplateValue[T any](template Template) (T, error) {
	value, ok := template.value.(T)
	if !ok {
		return value, Invalid("template does not match provider")
	}
	return value, nil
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
	return Provision(ctx, s, ProvisionOptions{Name: name})
}

// Provision supplies a fresh destination before invoking the driver's creation policy.
func Provision(ctx context.Context, s Source, opts ProvisionOptions) (SandboxRef, error) {
	if opts.Name == "" {
		var id [12]byte
		rand.Read(id[:])
		opts.Name = "enclave-" + hex.EncodeToString(id[:])
	}
	return s.create(ctx, opts)
}
