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

// Source encapsulates an adapter and its creation policy.
type Source struct {
	provider Driver
	err      error
	create   func(context.Context, string) (SandboxRef, error)
}

func Configure(p Driver, err error, create func(context.Context, string) (SandboxRef, error)) Source {
	return Source{p, err, create}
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
	return CreateWithIdleTimeout(ctx, s, name, 0)
}

type idleCreator interface {
	CreateWithIdleTimeout(context.Context, CreateOptions, time.Duration) (SandboxRef, error)
}

// CreateWithIdleTimeout uses native idle control where available and warns on fallback.
func CreateWithIdleTimeout(ctx context.Context, s Source, name string, timeout time.Duration) (SandboxRef, error) {
	if name == "" {
		var id [12]byte
		rand.Read(id[:])
		name = "enclave-" + hex.EncodeToString(id[:])
	}
	if timeout > 0 {
		if p, ok := s.provider.(idleCreator); ok {
			return p.CreateWithIdleTimeout(ctx, CreateOptions{RequestID: name}, timeout)
		}
		slog.WarnContext(ctx, "sandbox idle timeout unsupported, keeping provider defaults", "timeout", timeout)
	}
	if s.create != nil {
		return s.create(ctx, name)
	}
	return s.provider.Create(ctx, CreateOptions{RequestID: name})
}
