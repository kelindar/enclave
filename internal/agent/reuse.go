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

// Each stay in the cache gets its own entry. An old watcher can never
// evict a later entry for the same live connection.
type idleEntry struct {
	*liveSession
	deadline time.Time
	detached chan struct{}
	retiring bool // protected by Client.mu until detached
}

// Caller holds Client.mu. Process shutdown always happens outside the lock.
func (c *Client) detachIdle(ref SessionRef) *idleEntry {
	entry := c.idle[ref]
	if entry != nil {
		delete(c.idle, ref)
		close(entry.detached)
	}
	return entry
}

// A nil key discards the idle process unconditionally.
func (c *Client) takeSession(ref SessionRef, key *[32]byte) *liveSession {
	ref.Sandbox.Name = ""
	c.mu.Lock()
	entry := c.detachIdle(ref)
	c.mu.Unlock()
	switch {
	case entry == nil:
		return nil
	case key == nil || entry.key != *key || entry.retiring || !time.Now().Before(entry.deadline) || !entry.healthy():
		entry.close(true)
		return nil
	}
	return entry.liveSession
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
	entry := &idleEntry{liveSession: session, deadline: deadline, detached: make(chan struct{})}
	c.idle[ref] = entry
	go c.watchIdle(ref, entry)
	return true
}

func (c *Client) watchIdle(ref SessionRef, entry *idleEntry) {
	select {
	case <-time.After(time.Until(entry.deadline)):
	case <-entry.conn.Done():
	case <-entry.detached:
		return
	}
	c.mu.Lock()
	if c.idle[ref] != entry {
		c.mu.Unlock()
		return
	}
	// A new turn must wait for the old process to flush before reloading.
	entry.retiring = true
	c.mu.Unlock()
	entry.close(true)
	c.mu.Lock()
	if c.idle[ref] == entry {
		delete(c.idle, ref)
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
	var sessions []*idleEntry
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
	var sessions []*idleEntry
	for key := range c.idle {
		if sameSandbox(key.Sandbox, ref) {
			sessions = append(sessions, c.detachIdle(key))
		}
	}
	c.mu.Unlock()
	_ = closeSessions(sessions, false)
}

func closeSessions(sessions []*idleEntry, graceful bool) error {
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
	sessions := make([]*idleEntry, 0, len(c.idle))
	for ref := range c.idle {
		sessions = append(sessions, c.detachIdle(ref))
	}
	c.mu.Unlock()
	return closeSessions(sessions, true)
}
