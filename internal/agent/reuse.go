package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
)

func (c *Client) immutableHeaders() bool {
	_, create := c.provider.(sandbox.HeaderProvisioner)
	_, update := c.provider.(sandbox.HeaderUpdater)
	return create && !update
}

// Only the launch-relevant configuration and resolved credential values are
// hashed. A caller can return the same valid token from a different source.
func (c *Client) sessionKey(req Request, credentials resolvedCredentials) ([32]byte, error) {
	config := struct {
		Cwd, Model, BaseURL, Header, ModelToken string
		Delivery                                Delivery
		MCP                                     []acp.McpServer
		Headers                                 map[string]map[string]string
	}{
		Cwd:   c.config.Cwd,
		Model: req.Model.Name, BaseURL: req.Model.BaseURL, Header: req.Model.Auth.Header,
		ModelToken: credentials.model.Value, Delivery: req.Model.Auth.Delivery,
		MCP: credentials.mcp, Headers: credentials.headers,
	}
	// Immutable headers belong to the sandbox. A continuation omits them.
	if c.immutableHeaders() {
		config.Headers = nil
		if config.Delivery == External && c.config.Launch.Eino {
			config.Delivery = ""
			config.Header = ""
		}
	}
	data, err := json.Marshal(config)
	if err != nil {
		return [32]byte{}, failure("compare ACP configuration", sandbox.ErrInvalid, sandbox.NotDispatched, err)
	}
	return sha256.Sum256(data), nil
}

// All cache ownership transitions run under mu; closing a process never does.
func (c *Client) detachIdle(ref SessionRef) *liveSession {
	session := c.idle[ref]
	if session != nil {
		delete(c.idle, ref)
		close(session.idleStop)
		session.idleStop = nil
	}
	return session
}

// A nil key discards the idle process unconditionally.
func (c *Client) takeSession(ref SessionRef, key *[32]byte) *liveSession {
	ref.Sandbox.Name = ""
	c.mu.Lock()
	session := c.detachIdle(ref)
	c.mu.Unlock()
	switch {
	case session == nil:
		return nil
	case key == nil || session.key != *key || session.retiring || !time.Now().Before(session.idleUntil) || !session.healthy():
		session.close(true)
		return nil
	}
	return session
}

func (c *Client) keepSession(ref SessionRef, session *liveSession, credentials resolvedCredentials) bool {
	if c.config.ProcessIdleTimeout <= 0 || !session.healthy() {
		return false
	}
	deadline := time.Now().Add(c.config.ProcessIdleTimeout)
	if !credentials.expiresAt.IsZero() {
		credentialDeadline := credentials.expiresAt.Add(-c.config.MinimumTokenValidity)
		if credentialDeadline.Before(deadline) {
			deadline = credentialDeadline
		}
	}
	ref.Sandbox.Name = ""
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !deadline.After(time.Now()) {
		return false
	}
	session.idleUntil = deadline
	session.retiring = false
	session.idleStop = make(chan struct{})
	c.idle[ref] = session
	go c.watchIdle(ref, session, session.idleStop, deadline)
	return true
}

func (c *Client) watchIdle(ref SessionRef, session *liveSession, stop <-chan struct{}, deadline time.Time) {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-session.conn.Done():
	case <-stop:
		return
	}
	c.mu.Lock()
	if c.idle[ref] != session || session.idleStop != stop {
		c.mu.Unlock()
		return
	}
	// Keep a closing process discoverable until shutdown completes so a new
	// run cannot race its final persistence flush.
	session.retiring = true
	c.mu.Unlock()
	session.close(true)
	c.mu.Lock()
	if c.idle[ref] == session && session.idleStop == stop {
		c.detachIdle(ref)
	}
	c.mu.Unlock()
}

// The map contains only strings and cannot fail JSON encoding.
func headerKey(headers map[string]map[string]string) [32]byte {
	data, _ := json.Marshal(headers)
	return sha256.Sum256(data)
}

func (c *Client) prepareHeaderUpdate(active *activeRun, ref sandbox.SandboxRef, key [32]byte) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return failure("rotate sandbox credentials", sandbox.ErrState, sandbox.NotDispatched, nil)
	}
	for other := range c.active {
		if other != active && sameSandbox(other.ref.Sandbox, ref) {
			c.mu.Unlock()
			return failure("rotate sandbox credentials with active turns", sandbox.ErrConflict, sandbox.NotDispatched, nil)
		}
	}
	active.exclusive = true
	for record := range c.processes {
		if sameSandbox(record.ref, ref) && record.headers != key {
			record.required = true
		}
	}
	var sessions []*liveSession
	for id, session := range c.idle {
		if sameSandbox(id.Sandbox, ref) && session.retirement.headers != key {
			sessions = append(sessions, c.detachIdle(id))
		}
	}
	c.mu.Unlock()
	// The provider must not see the replacement until incompatible processes close.
	if err := closeSessions(sessions, true); err != nil {
		return failure("retire incompatible ACP processes", sandbox.ErrTemporary, sandbox.NotDispatched, err)
	}
	for _, session := range sessions {
		if session.retireErr != nil {
			return failure("confirm incompatible ACP process exit", sandbox.ErrState, sandbox.NotDispatched, session.retireErr)
		}
	}
	return c.checkRetirements(ref)
}

func (c *Client) checkRetirements(ref sandbox.SandboxRef) error {
	if c.processes == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for record := range c.processes {
		if sameSandbox(record.ref, ref) && record.required {
			return failure("confirm incompatible ACP process exit", sandbox.ErrState, sandbox.NotDispatched, nil)
		}
	}
	return nil
}

func (c *Client) discardSandbox(ref sandbox.SandboxRef) {
	c.mu.Lock()
	var sessions []*liveSession
	for key := range c.idle {
		if sameSandbox(key.Sandbox, ref) {
			sessions = append(sessions, c.detachIdle(key))
		}
	}
	c.mu.Unlock()
	_ = closeSessions(sessions, false)
}

func closeSessions(sessions []*liveSession, graceful bool) error {
	if len(sessions) == 0 {
		return nil
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 8)
	for _, session := range sessions {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			session.close(graceful)
		})
	}
	wg.Wait()
	var err error
	for _, session := range sessions {
		if session.closeErr != nil {
			err = errors.Join(err, failure("close ACP process", sandbox.ErrTemporary, sandbox.Unknown, session.closeErr))
		}
	}
	return err
}

// Close releases idle processes and prevents new runs. Admitted turns may finish
// normally and release their processes on return.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	sessions := make([]*liveSession, 0, len(c.idle))
	for ref := range c.idle {
		sessions = append(sessions, c.detachIdle(ref))
	}
	c.mu.Unlock()
	return closeSessions(sessions, true)
}
