package agent

import (
	"context"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Session tracks a single conversation on a shared Client. Close the Client
// at shutdown. Text-only conversations retain completed Eino messages locally.
// Once the caller supplies a transcript it must keep supplying it.
type Session struct {
	client  *Client
	mu      sync.Mutex
	ref     SessionRef
	running bool
	history []Message
}

// NewSession binds a validated reference. A saved conversation must resume
// with caller-supplied history. A fresh conversation starts with an empty slice.
func (c *Client) NewSession(ref SessionRef) *Session {
	s := &Session{client: c, ref: ref}
	if ref.SessionID == "" {
		s.history = []Message{}
	}
	return s
}

// CloseClient releases the client owned by a standalone SDK session.
func (s *Session) CloseClient() error { return s.client.Close() }

// Ref returns the current reference. SessionID is empty until SessionReady.
func (s *Session) Ref() SessionRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ref
}

// Text builds a single text prompt. Set other Request fields as needed.
func Text(prompt string) Request {
	return Request{Input: []acp.ContentBlock{acp.TextBlock(prompt)}}
}

// Run targets this session. Leave Request.Create, Sandbox and Session unset.
// Persist SessionReady before returning from emit. As with Client.Run, never
// replay an uncertain turn. Overlapping calls fail without dispatch.
func (s *Session) Run(ctx context.Context, req Request, emit EventHandler) (Result, error) {
	if req.Session != nil || req.Sandbox != nil || req.Create != (sandbox.CreateOptions{}) {
		return Result{}, sandbox.Invalid("override session target")
	}
	s.mu.Lock()
	ref := s.ref
	local := req.History == nil
	switch {
	case s.running:
		s.mu.Unlock()
		return Result{}, failure("run busy session", sandbox.ErrConflict, sandbox.NotDispatched, nil)
	case !local:
		s.history = nil
	case s.client.config.Launch.Eino:
		if ref.SessionID != "" && s.history == nil {
			s.mu.Unlock()
			return Result{}, sandbox.Invalid("restore session history")
		}
		req.History = s.history
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	if ref.SessionID == "" {
		req.Sandbox = &ref.Sandbox
	} else {
		req.Session = &ref
	}
	result, err := s.client.Run(ctx, req, func(event Event) error {
		if event.Type == SessionReady {
			s.mu.Lock()
			s.ref = *event.Session
			s.mu.Unlock()
		}
		if emit != nil {
			return emit(event)
		}
		return nil
	})

	if s.client.config.Launch.Eino && err == nil && result.Complete() {
		transcript := append(slices.Clip(req.History), result.Messages...)
		if err := ValidateHistory(transcript); err != nil {
			return result, err
		}
		if local {
			s.history = transcript
		}
	}
	return result, err
}
