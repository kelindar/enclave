package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
)

// A connection can outlive a turn. Each callback captures the current turn so
// a late permission response cannot change the next turn's state.
type connectionPeer struct {
	current atomic.Pointer[peer]
}

var _ acp.Client = (*connectionPeer)(nil)

func (p *connectionPeer) SessionUpdate(ctx context.Context, update acp.SessionNotification) error {
	if turn := p.current.Load(); turn != nil {
		return turn.SessionUpdate(ctx, update)
	}
	return nil
}

func (p *connectionPeer) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if turn := p.current.Load(); turn != nil {
		return turn.RequestPermission(ctx, req)
	}
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{}}}, nil
}

type liveSession struct {
	process       sandbox.Process
	stop          context.CancelFunc
	conn          *acp.ClientSideConnection
	router        *connectionPeer
	caps          acp.AgentCapabilities
	eino          bool
	worker        einowire.Capabilities
	bindingExpiry time.Time
	key           [32]byte
	owner         *Client
	retirement    *processRetirement
	retireErr     error
	closeOnce     sync.Once
	closeErr      error
	// Idle fields are protected by Client.mu while stored in the cache.
	idleStop  chan struct{}
	idleUntil time.Time
	retiring  bool
}

func (s *liveSession) validate(req Request, mcp []acp.McpServer, requireWorker bool) error {
	if err := validateCapabilities(req.Input, mcp, s.caps); err != nil {
		return err
	}
	if !s.eino && !requireWorker && !requiresEino(req) && req.TurnID == "" {
		return nil
	}
	if !s.eino || s.worker.Major != einowire.Major || req.TurnID != "" && !s.worker.TurnID || len(req.Settings.LocalTools) > 0 && !s.worker.ToolEvents {
		return failure("incompatible Eino worker or missing feature", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
	}
	return nil
}

func (s *liveSession) healthy() bool {
	select {
	case <-s.conn.Done():
		return false
	default:
		return true
	}
}

// Track only the binding and identity after local connection cleanup. A record
// is removed only when the provider confirms the exit or sandbox deletion.
type processRetirement struct {
	ref        sandbox.SandboxRef
	headers    [32]byte
	required   bool // protected by Client.mu
	unresolved bool // Wait ended without proof of exit
}

func (c *Client) confirmRetirement(record *processRetirement) {
	if record == nil {
		return
	}
	c.mu.Lock()
	delete(c.processes, record)
	c.mu.Unlock()
}

// No further confirmation can arrive for this record. Equivalent failures
// need only one guard until the sandbox is deleted.
func (c *Client) unresolvedExit(record *processRetirement) {
	if record == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for other := range c.processes {
		if other.unresolved && sameSandbox(other.ref, record.ref) && other.headers == record.headers {
			other.required = other.required || record.required
			delete(c.processes, record)
			return
		}
	}
	record.unresolved = true
}

func (s *liveSession) close(graceful bool) error {
	s.closeOnce.Do(func() {
		defer s.stop()
		s.retireErr, s.closeErr = finishProcess(s, graceful && s.healthy())
	})
	// Ordinary eviction/shutdown is best-effort. Credential replacement checks
	// the observed retirement separately from the local close result.
	return s.closeErr
}

// EOF gives the harness a bounded opportunity to exit. Wait is independent of
// EOF and transport shutdown so late provider confirmation can clear the record.
func finishProcess(s *liveSession, graceful bool) (retireErr, closeErr error) {
	process, owner, retirement := s.process, s.owner, s.retirement
	exited := make(chan error, 1)
	go func() {
		result, err := process.Wait()
		if err != nil || result.ExitCode == nil {
			owner.unresolvedExit(retirement)
			exited <- failure("observe ACP process exit", sandbox.ErrUnknown, sandbox.Unknown, err)
			return
		}
		owner.confirmRetirement(retirement)
		exited <- nil
	}()
	if !graceful {
		closeErr = process.Close()
		select {
		case retireErr = <-exited:
		default:
			retireErr = failure("observe ACP process exit after disconnect", sandbox.ErrUnknown, sandbox.Unknown, nil)
		}
		return retireErr, closeErr
	}
	go func() { _ = process.Stdin().Close() }()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case retireErr = <-exited:
	case <-timer.C:
		retireErr = failure("wait for ACP process exit", sandbox.ErrUnknown, sandbox.Unknown, context.DeadlineExceeded)
	}
	return retireErr, process.Close()
}

func (c *Client) openSession(ctx context.Context, req Request, credentials resolvedCredentials, ref *SessionRef, active *activeRun) (_ *liveSession, err error) {
	cmd, err := c.config.Launch.Start(ctx, c.provider, ref.Sandbox, req.Model, credentials.model)
	if err != nil {
		return nil, launchError(err)
	}
	if err := sandbox.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	if err := credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
		return nil, err
	}
	// A process's lifetime is independent of the context of an individual turn.
	processCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	stopSetup := context.AfterFunc(ctx, stop)
	defer stopSetup()
	var record *processRetirement
	if c.processes != nil {
		record = &processRetirement{ref: ref.Sandbox, headers: headerKey(credentials.headers)}
		c.mu.Lock()
		c.processes[record] = struct{}{}
		c.mu.Unlock()
	}
	process, err := c.provider.OpenProcess(processCtx, ref.Sandbox, cmd)
	if err != nil {
		stop()
		var failure *sandbox.Error
		if errors.As(err, &failure) && (failure.Outcome == sandbox.NotDispatched || failure.Outcome == sandbox.Rejected) {
			c.confirmRetirement(record)
		} else {
			c.unresolvedExit(record)
		}
		return nil, err
	}
	closeSetup := context.AfterFunc(ctx, func() { _ = process.Close() })
	defer closeSetup()
	go func() { _, _ = io.Copy(io.Discard, process.Stderr()) }()
	router := &connectionPeer{}
	conn := acp.NewClientSideConnection(router, process.Stdin(), process.Stdout())
	conn.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	session := &liveSession{process: process, stop: stop, conn: conn, router: router, owner: c, retirement: record}
	defer func() {
		if err != nil {
			session.close(false)
		}
	}()
	initialized, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	if err != nil {
		return nil, protocolError("initialize ACP", sandbox.NotDispatched, err)
	}
	if initialized.ProtocolVersion != 1 {
		return nil, failure("negotiate ACP version", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
	}
	session.caps = initialized.AgentCapabilities
	_ = initialized.Meta.Get(einowire.Key, &session.eino)
	if err := initialized.Meta.Get(einowire.WorkerKey, &session.worker); err != nil {
		session.worker = einowire.Capabilities{}
	}
	if err := session.validate(req, credentials.mcp, c.config.Launch.Eino); err != nil {
		return nil, err
	}
	if err := c.establishSession(ctx, conn, session.caps, req, credentials, ref, active); err != nil {
		return nil, err
	}
	return session, nil
}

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

func (c *Client) takeIdle(ref SessionRef) *liveSession {
	ref.Sandbox.Name = ""
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detachIdle(ref)
}

func (c *Client) takeSession(ref SessionRef, key [32]byte) *liveSession {
	session := c.takeIdle(ref)
	if session == nil {
		return nil
	}
	if session.key != key || session.retiring || !time.Now().Before(session.idleUntil) || !session.healthy() {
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

func (c *Client) discardIdle(ref SessionRef) {
	if session := c.takeIdle(ref); session != nil {
		session.close(true)
	}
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
	var wg sync.WaitGroup
	limit := make(chan struct{}, 8)
	failures := make(chan error, len(sessions))
	for _, session := range sessions {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			if err := session.close(graceful); err != nil {
				failures <- failure("close ACP process", sandbox.ErrTemporary, sandbox.Unknown, err)
			}
		})
	}
	wg.Wait()
	close(failures)
	var err error
	for failure := range failures {
		err = errors.Join(err, failure)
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
