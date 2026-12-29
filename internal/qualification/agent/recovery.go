package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/munito"
)

const recoveryLabel = "enclave_request_id"

type pendingCreation struct {
	Provider  string
	RequestID string
}

// Record only the fresh recovery input. Headers and prompt data stay out of the journal.
func (s *savedState) trackCreation(file, name string, p agent.Provider, create agent.Provision) agent.Provision {
	return func(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
		if s.Pending != nil || opts.RequestID == "" || s.Session.Sandbox.ID != "" {
			return sandbox.SandboxRef{}, errors.New("cannot provision without a fresh recovery input")
		}
		s.Pending = &pendingCreation{name, opts.RequestID}
		if err := saveState(file, *s); err != nil {
			return sandbox.SandboxRef{}, err
		}
		var ref sandbox.SandboxRef
		var err error
		switch {
		case create != nil:
			ref, err = create(ctx, opts, headers)
		case len(headers) == 0:
			ref, err = p.Create(ctx, opts)
		default:
			if h, ok := p.(sandbox.HeaderProvisioner); ok {
				ref, err = h.CreateWithHeaders(ctx, opts, headers)
			} else {
				err = sandbox.ErrUnsupported
			}
		}
		failure, classified := errors.AsType[*sandbox.Error](err)
		switch {
		case err == nil || classified && failure.Outcome == sandbox.Confirmed:
			s.Session.Sandbox = ref
		case err == sandbox.ErrUnsupported, classified && (failure.Outcome == sandbox.NotDispatched || failure.Outcome == sandbox.Rejected):
			// No resource was created.
		default:
			return ref, err
		}
		s.Pending = nil
		return ref, errors.Join(err, saveState(file, *s))
	}
}

type nameResolver interface {
	ResolveName(context.Context, string) (sandbox.SandboxRef, error)
}
type sandboxLister interface {
	ListSandboxes(context.Context, ...munito.SandboxListOptions) (munito.SandboxPage, error)
}

func (s *savedState) recoverCreation(ctx context.Context, name string, p agent.Provider, file string) error {
	pending := s.Pending
	if pending.Provider != name || pending.RequestID == "" || s.Session.Sandbox.ID != "" {
		return errors.New("check pending creation and provider in session file")
	}
	id := pending.RequestID
	var ref sandbox.SandboxRef
	var err error
	switch name {
	case "sprites", "upstash":
		resolver, ok := p.(nameResolver)
		if !ok {
			return sandbox.ErrUnsupported
		}
		ref, err = resolver.ResolveName(ctx, id)
		if err == nil && ref.Name != id {
			err = sandbox.ErrStale
		}
	case "cloudflare":
		ref = sandbox.SandboxRef{Provider: name, ID: id}
		_, err = p.Status(ctx, ref)
	case "munito":
		// A read-only lookup avoids reissuing Create outside the idempotency window.
		var page munito.SandboxPage
		lister, ok := p.(sandboxLister)
		if !ok {
			return sandbox.ErrUnsupported
		}
		page, err = lister.ListSandboxes(ctx, munito.SandboxListOptions{Metadata: []string{recoveryLabel + "=" + id}, Limit: 2})
		if err == nil {
			if len(page.Data) != 1 || page.HasMore || page.Data[0].Metadata[recoveryLabel] != id {
				err = sandbox.ErrUnknown
			} else {
				ref = sandbox.SandboxRef{Provider: name, ID: page.Data[0].ID}
			}
		}
	}
	if err == nil {
		err = sandbox.ValidateRef(ref, name)
	}
	if err != nil {
		return fmt.Errorf("creation %s on %s remains unresolved; check the original account before retrying: %w", id, name, err)
	}
	s.Session.Sandbox = ref
	s.Pending = nil
	return saveState(file, *s)
}
