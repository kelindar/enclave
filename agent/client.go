// Package agent runs ACP agents in remote Enclave sandboxes.
package agent

import (
	"context"
	"errors"
	"path"
	"sync"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/internal/einowire"
)

// ErrRecreationRequired means an immutable external binding cannot be changed.
// The caller chooses whether to provision a replacement.
var ErrRecreationRequired = errors.New("sandbox recreation required")

// Provider supports sandbox operations and bidirectional ACP processes.
type Provider interface {
	sandbox.Provider
	sandbox.ProcessOpener
}

// SessionRef identifies one ACP session in its owning sandbox.
type SessionRef struct {
	Sandbox   sandbox.SandboxRef `json:"sandbox"`
	SessionID string             `json:"session_id"`
}

// Request targets a new sandbox (Create), an existing Sandbox, or an existing
// Session. Supply only one target. Keep inputs unchanged until Run returns.
type Request struct {
	// TurnID is optional, non-secret correlation data (up to 128 visible ASCII bytes).
	// It grants no authority and does not deduplicate a repeated request.
	TurnID  string
	Session *SessionRef
	Sandbox *sandbox.SandboxRef
	Create  sandbox.CreateOptions
	Input   []acp.ContentBlock
	// History contains the canonical messages before Input. The caller owns
	// the transcript and supplies it on every Eino turn, including warm turns.
	History    []*schema.Message
	Settings   EinoSettings
	Model      ModelConfig
	MCPServers []MCPServer
	// A nil Outbound preserves existing external headers when no new external
	// credentials are supplied. A non-nil slice replaces the complete map.
	Outbound   []EndpointCredential
	Permission PermissionHandler
}

type EventType string

const (
	SessionReady        EventType = "session.ready"
	SessionUpdate       EventType = "session.update"
	PermissionRequested EventType = "permission.requested"
	PermissionResolved  EventType = "permission.resolved"
	TurnCompleted       EventType = "turn.completed"
	TurnFailed          EventType = "turn.failed"
)

// ToolEvent reports a local handler in progress, completed, failed or cancelled.
// ID matches the ACP tool call. DurationMS is elapsed time at completion.
type ToolEvent = einowire.ToolEvent

type Event struct {
	Tool       *ToolEvent                     `json:"tool,omitempty"`
	TurnID     string                         `json:"turn_id,omitempty"`
	Type       EventType                      `json:"type"`
	Session    *SessionRef                    `json:"session,omitempty"`
	Update     *acp.SessionNotification       `json:"update,omitempty"`
	Permission *acp.RequestPermissionRequest  `json:"permission,omitempty"`
	Decision   *acp.RequestPermissionResponse `json:"decision,omitempty"`
	StopReason acp.StopReason                 `json:"stop_reason,omitempty"`
	Error      *EventError                    `json:"error,omitempty"`
}

type EventError struct {
	Message string          `json:"message"`
	Outcome sandbox.Outcome `json:"outcome"`
}

// EventHandler runs synchronously. Return promptly. An error at SessionReady
// prevents dispatch. Use Cancel, never CancelAndWait, inside a callback.
type EventHandler func(Event) error

// PermissionHandler must return promptly and must not wait for its own turn.
type PermissionHandler func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)

// Result may include a sandbox before a session exists, or partial output
// after a failure. Preserve known references even when Run returns an error.
type Result struct {
	TurnID     string             `json:"turn_id,omitempty"`
	Session    SessionRef         `json:"session"`
	Output     []acp.ContentBlock `json:"output,omitempty"`
	StopReason acp.StopReason     `json:"stop_reason,omitempty"`
	Usage      *acp.Usage         `json:"usage,omitempty"`
	// Messages is the Eino turn delta, including the current user input.
	Messages []*schema.Message `json:"messages,omitempty"`
}

// Complete reports a normal end or refusal. Also check the Run error and
// validate the combined history before committing Messages.
func (r Result) Complete() bool {
	return r.StopReason == acp.StopReasonEndTurn || r.StopReason == acp.StopReasonRefusal
}

// Launch describes a worker. Validate runs before provisioning and must have
// no side effects. Start runs only on a cold turn and returns an ACP command.
// Only internal delivery supplies the model token. Keep launch inputs stable
// while process reuse is enabled.
type Launch struct {
	// Eino requires a compatible Enclave worker even for a plain first prompt.
	Eino     bool
	Validate func(ModelConfig) error
	Start    func(context.Context, sandbox.Provider, sandbox.SandboxRef, ModelConfig, Token) (sandbox.Command, error)
}

// Provision permits callers to supply provider-specific create options. When
// headers is nonempty it must configure external injection or return an error.
type Provision func(context.Context, sandbox.CreateOptions, map[string]map[string]string) (sandbox.SandboxRef, error)

// Config supplies an absolute remote working directory and worker launcher.
// Provision overrides default creation. MinimumTokenValidity reserves time
// before credential expiry. Zero accepts any unexpired credential.
type Config struct {
	Cwd                  string
	Launch               Launch
	Provision            Provision
	MinimumTokenValidity time.Duration
	// ProcessIdleTimeout enables reuse of completed, connected ACP processes.
	// Zero closes the process after each turn. A reused process skips Launch.
	ProcessIdleTimeout time.Duration
}

// Client supports concurrent turns on different sessions. Close it to release idle processes.
type Client struct {
	provider  Provider
	config    Config
	mu        sync.Mutex
	active    map[*activeRun]struct{}
	idle      map[SessionRef]*liveSession
	processes map[*processRetirement]struct{}
	closed    bool
}

type activeRun struct {
	ref        SessionRef
	cancel     context.CancelFunc
	done       chan struct{}
	stopReason acp.StopReason
	err        error
	exclusive  bool // header replacement or sandbox deletion
}

// New requires an absolute working directory and Launch.Start. It makes no
// provider calls. Keep the launcher and inputs it captures stable until Close.
func New(provider Provider, config Config) (*Client, error) {
	if provider == nil || config.Launch.Start == nil || !path.IsAbs(config.Cwd) || config.MinimumTokenValidity < 0 || config.ProcessIdleTimeout < 0 {
		return nil, failure("configure ACP client", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	return &Client{provider: provider, config: config, active: make(map[*activeRun]struct{}), idle: make(map[SessionRef]*liveSession), processes: make(map[*processRetirement]struct{})}, nil
}

// Run includes the sandbox reference in the result when known, even on failure.
// Persist SessionReady before dispatch. Do not replay an unknown turn.
// A nil handler discards events. Cancelling ctx requests remote cancellation.
// Only commit Messages when err is nil, Complete is true and ValidateHistory
// accepts the combined transcript. The caller owns the returned messages.
func (c *Client) Run(ctx context.Context, req Request, emit EventHandler) (result Result, err error) {
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result.TurnID = req.TurnID
	listener := &peer{turnID: req.TurnID, emit: emit, permission: req.Permission, cancel: cancel, turnCtx: turnCtx}
	defer func() {
		if err != nil {
			detail := EventError{Message: sandbox.ErrUnknown.Error(), Outcome: sandbox.Unknown}
			var apiErr *sandbox.Error
			if errors.As(err, &apiErr) {
				detail.Message, detail.Outcome = apiErr.Error(), apiErr.Outcome
			}
			detail.Message = redactString(detail.Message, listener.secrets)
			_ = listener.publish(Event{Type: TurnFailed, Error: &detail, StopReason: result.StopReason})
		}
	}()
	result.Session, err = c.validateRequest(req)
	if err != nil {
		return result, err
	}
	meta, err := einoPromptMeta(req)
	if err != nil {
		return result, failure("encode Eino request", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	active := &activeRun{cancel: cancel, done: make(chan struct{})}
	defer func() { c.release(active, result.StopReason, err) }()
	if result.Session.Sandbox.ID != "" {
		if err := c.reserve(active, result.Session); err != nil {
			return result, err
		}
	}
	credentials, err := c.prepare(turnCtx, req, &result.Session, active)
	listener.secrets = credentials.secrets
	if err != nil {
		if req.Session != nil {
			c.discardIdle(*req.Session)
		}
		var apiErr *sandbox.Error
		if !errors.As(err, &apiErr) && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			err = failure("prepare agent turn", sandbox.ErrState, sandbox.NotDispatched, err)
		}
		return result, err
	}
	return c.runSession(turnCtx, req, meta, result, credentials, active, listener)
}

func (c *Client) validateRequest(req Request) (SessionRef, error) {
	var ref SessionRef
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ref, failure("run on closed ACP client", sandbox.ErrState, sandbox.NotDispatched, nil)
	}
	if (req.Session != nil || req.Sandbox != nil) && req.Create != (sandbox.CreateOptions{}) {
		return ref, failure("combine creation and existing sandbox", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	if !einowire.ValidTurnID(req.TurnID) || req.Session != nil && req.Sandbox != nil || len(req.Input) == 0 {
		return ref, failure("validate agent request", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	if validate := c.config.Launch.Validate; validate != nil {
		if err := validate(req.Model); err != nil {
			return ref, failure("validate agent launch", sandbox.ErrInvalid, sandbox.NotDispatched, err)
		}
	}
	for _, part := range req.Input {
		if err := part.Validate(); err != nil {
			return ref, failure("validate prompt content", sandbox.ErrInvalid, sandbox.NotDispatched, err)
		}
	}
	if req.Session != nil {
		ref = *req.Session
		if ref.SessionID == "" || ref.Sandbox.ID == "" {
			return ref, failure("validate session", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	if req.Sandbox != nil {
		ref.Sandbox = *req.Sandbox
		if ref.Sandbox.ID == "" {
			return ref, failure("validate existing sandbox", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	return ref, nil
}

// Sandbox IDs are immutable within a provider account; Name is routing metadata.
func sameSandbox(a, b sandbox.SandboxRef) bool {
	return a.Provider == b.Provider && a.ID == b.ID
}

func (c *Client) reserve(active *activeRun, ref SessionRef) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Deletion holds an exclusive reservation without a turn and remains valid after Close.
	if c.closed && active.cancel != nil {
		return failure("admit agent turn", sandbox.ErrState, sandbox.NotDispatched, nil)
	}
	// ponytail: scan in-flight turns; index by sandbox if admission becomes a bottleneck.
	for other := range c.active {
		if other == active || !sameSandbox(other.ref.Sandbox, ref.Sandbox) {
			continue
		}
		if other.exclusive || active.exclusive || ref.SessionID != "" && other.ref.SessionID == ref.SessionID {
			return failure("admit agent turn", sandbox.ErrConflict, sandbox.NotDispatched, nil)
		}
	}
	active.ref = ref
	c.active[active] = struct{}{}
	return nil
}

func (c *Client) release(active *activeRun, reason acp.StopReason, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.active[active]; exists {
		active.stopReason, active.err = reason, err
		delete(c.active, active)
		close(active.done)
	}
}

func (c *Client) prepare(ctx context.Context, req Request, ref *SessionRef, active *activeRun) (credentials resolvedCredentials, err error) {
	if err := validateCredentials(req); err != nil {
		return credentials, err
	}
	if err = credentials.resolveFor(ctx, req, c.config.MinimumTokenValidity, External); err != nil {
		return credentials, err
	}
	existing := ref.Sandbox.ID != ""
	if !existing {
		ref.Sandbox, err = c.provision(ctx, req.Create, credentials.headers)
		if err != nil {
			return credentials, err
		}
		if err := c.reserve(active, *ref); err != nil {
			return credentials, err
		}
	}
	running, err := c.recoverSandbox(ctx, ref.Sandbox)
	if err != nil {
		return credentials, err
	}
	if !running && req.Session != nil {
		c.discardIdle(*req.Session)
	}
	if credentials.headers != nil && (existing || credentials.expired(c.config.MinimumTokenValidity)) {
		updater, ok := c.provider.(sandbox.HeaderUpdater)
		if !ok {
			if !existing {
				return credentials, failure("validate provisioning credential expiration", ErrRecreationRequired, sandbox.NotDispatched, sandbox.ErrAuth)
			}
			if _, ok := c.provider.(sandbox.HeaderProvisioner); ok {
				return credentials, failure("replace immutable headers", ErrRecreationRequired, sandbox.NotDispatched, sandbox.ErrUnsupported)
			}
			return credentials, failure("change provisioning headers", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
		// Refresh a mutable binding if the credential aged during provisioning or wake.
		if credentials.expired(c.config.MinimumTokenValidity) {
			credentials = resolvedCredentials{}
			if err = credentials.resolveFor(ctx, req, c.config.MinimumTokenValidity, External); err != nil {
				return credentials, err
			}
		}
		if err := c.prepareHeaderUpdate(active, ref.Sandbox, headerKey(credentials.headers)); err != nil {
			return credentials, err
		}
		if err := credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
			return credentials, err
		}
		if err = updater.UpdateHeaders(ctx, ref.Sandbox, credentials.headers); err != nil {
			return credentials, err
		}
	}
	if c.immutableHeaders() {
		credentials.bindingExpiry = credentials.expiresAt
	}
	if err := c.checkRetirements(ref.Sandbox); err != nil {
		return credentials, err
	}
	// Provisioning-time headers may be immutable. Reject an expired binding before
	// configuring the harness; the result includes the sandbox for caller recovery.
	if err = credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
		return credentials, err
	}
	if err = credentials.resolveFor(ctx, req, c.config.MinimumTokenValidity, Internal); err != nil {
		return credentials, err
	}
	return credentials, credentials.checkValidity(c.config.MinimumTokenValidity)
}

func (c *Client) runSession(ctx context.Context, req Request, meta acp.Meta, result Result, credentials resolvedCredentials, active *activeRun, listener *peer) (out Result, err error) {
	out = result
	var key [32]byte
	var session *liveSession
	if c.config.ProcessIdleTimeout > 0 {
		key, err = c.sessionKey(req, credentials)
		if err != nil {
			return out, err
		}
		if req.Session != nil {
			session = c.takeSession(*req.Session, key)
		}
	}
	reused := session != nil
	if session == nil {
		session, err = c.openSession(ctx, req, credentials, &out.Session, active)
		if err != nil {
			return out, err
		}
		session.key = key
		session.bindingExpiry = credentials.bindingExpiry
	}
	credentials.bindingExpiry = session.bindingExpiry
	if !session.bindingExpiry.IsZero() && (credentials.expiresAt.IsZero() || session.bindingExpiry.Before(credentials.expiresAt)) {
		credentials.expiresAt = session.bindingExpiry
	}
	defer func() {
		session.router.current.Store(nil)
		if err == nil && ctx.Err() == nil && out.StopReason != acp.StopReasonCancelled && c.keepSession(out.Session, session, credentials) {
			return
		}
		session.close(out.StopReason != "")
	}()
	if reused {
		if err := validateCapabilities(req.Input, credentials.mcp, session.caps); err != nil {
			return out, err
		}
	}
	if err := session.compatible(req, c.config.Launch.Eino); err != nil {
		return out, err
	}
	if !session.eino {
		meta = nil
	}
	ref := out.Session
	if err := listener.publish(Event{Type: SessionReady, Session: &ref}); err != nil {
		return out, failure("persist agent session", sandbox.ErrState, sandbox.NotDispatched, err)
	}
	if err := credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, failure("start agent turn", sandbox.ErrState, sandbox.NotDispatched, err)
	}
	if !session.healthy() {
		return out, failure("start agent turn", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	listener.start(ref.SessionID)
	session.router.current.Store(listener)
	response, promptErr := prompt(ctx, session.conn, session.process, acp.PromptRequest{SessionId: acp.SessionId(ref.SessionID), Prompt: req.Input, Meta: meta})
	session.router.current.Store(nil)
	if redactString(string(response.StopReason), credentials.secrets) != string(response.StopReason) {
		out.Output, _ = listener.finish()
		return out, failure("sanitize agent stop reason", sandbox.ErrState, sandbox.Unknown, nil)
	}
	out.StopReason = response.StopReason
	out.Output, err = listener.finish()
	outcome := sandbox.Unknown
	if response.StopReason != "" {
		outcome = sandbox.Confirmed
	}
	var usageErr error
	out.Usage, usageErr = sanitize(response.Usage, credentials.secrets)
	if err != nil {
		return out, failure("deliver agent update", sandbox.ErrState, outcome, err)
	}
	if promptErr != nil {
		return out, protocolError("execute agent prompt", outcome, promptErr)
	}
	if response.StopReason == "" {
		return out, failure("complete agent prompt", sandbox.ErrUnknown, sandbox.Unknown, nil)
	}
	if usageErr != nil {
		return out, failure("sanitize agent usage", sandbox.ErrState, sandbox.Confirmed, usageErr)
	}
	if session.eino {
		out.Messages, err = einoMessages(response.Meta, credentials.secrets)
		if err != nil {
			return out, failure("decode Eino turn messages", sandbox.ErrState, sandbox.Confirmed, nil)
		}
	}
	if err := listener.publish(Event{Type: TurnCompleted, StopReason: out.StopReason}); err != nil {
		return out, failure("deliver agent completion", sandbox.ErrState, sandbox.Confirmed, err)
	}
	return out, nil
}

func (c *Client) establishSession(ctx context.Context, conn *acp.ClientSideConnection, caps acp.AgentCapabilities, req Request, credentials resolvedCredentials, ref *SessionRef, active *activeRun) error {
	if err := validateCapabilities(req.Input, credentials.mcp, caps); err != nil {
		return err
	}
	if err := credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
		return err
	}
	if req.Session != nil {
		return c.resume(ctx, conn, caps, *ref, credentials.mcp, einowire.TurnMeta(req.TurnID))
	}
	created, err := conn.NewSession(ctx, acp.NewSessionRequest{Meta: einowire.TurnMeta(req.TurnID), Cwd: c.config.Cwd, McpServers: credentials.mcp})
	if err != nil {
		return protocolError("create agent session", sandbox.NotDispatched, err)
	}
	if created.SessionId == "" || redactString(string(created.SessionId), credentials.secrets) != string(created.SessionId) {
		return failure("create agent session", sandbox.ErrUnknown, sandbox.NotDispatched, nil)
	}
	ref.SessionID = string(created.SessionId)
	return c.reserve(active, *ref)
}

func (c *Client) provision(ctx context.Context, options sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
	if c.config.Provision != nil {
		return c.config.Provision(ctx, options, headers)
	}
	if len(headers) != 0 {
		provisioner, ok := c.provider.(sandbox.HeaderProvisioner)
		if !ok {
			return sandbox.SandboxRef{}, failure("configure external credentials", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
		return provisioner.CreateWithHeaders(ctx, options, headers)
	}
	return c.provider.Create(ctx, options)
}

func (c *Client) recoverSandbox(ctx context.Context, ref sandbox.SandboxRef) (bool, error) {
	readyCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	status, err := c.provider.Status(readyCtx, ref)
	for err == nil && status.State == sandbox.Pending {
		timer := time.NewTimer(time.Second)
		select {
		case <-readyCtx.Done():
			timer.Stop()
			return false, failure("wait for agent sandbox", sandbox.ErrTemporary, sandbox.NotDispatched, readyCtx.Err())
		case <-timer.C:
		}
		status, err = c.provider.Status(readyCtx, ref)
	}
	if err != nil {
		return false, err
	}
	if status.State == sandbox.Paused {
		if resumer, ok := c.provider.(sandbox.SandboxResumer); ok {
			return false, resumer.ResumeSandbox(ctx, ref)
		}
	}
	if status.State == sandbox.Failed {
		return false, failure("recover agent sandbox", sandbox.ErrState, sandbox.NotDispatched, nil)
	}
	return status.State == sandbox.Running, nil
}

func (c *Client) resume(ctx context.Context, conn *acp.ClientSideConnection, caps acp.AgentCapabilities, ref SessionRef, mcp []acp.McpServer, meta acp.Meta) error {
	if caps.SessionCapabilities.Resume != nil {
		_, err := conn.ResumeSession(ctx, acp.ResumeSessionRequest{Meta: meta, Cwd: c.config.Cwd, SessionId: acp.SessionId(ref.SessionID), McpServers: mcp})
		if err != nil {
			return protocolError("resume agent session", sandbox.NotDispatched, err)
		}
		return nil
	}
	if caps.LoadSession {
		_, err := conn.LoadSession(ctx, acp.LoadSessionRequest{Meta: meta, Cwd: c.config.Cwd, SessionId: acp.SessionId(ref.SessionID), McpServers: mcp})
		if err != nil {
			return protocolError("load agent session", sandbox.NotDispatched, err)
		}
		return nil
	}
	return failure("continue agent session", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
}

func prompt(ctx context.Context, conn *acp.ClientSideConnection, process sandbox.Process, request acp.PromptRequest) (acp.PromptResponse, error) {
	promptCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	finished := make(chan struct{})
	joined := make(chan struct{})
	defer func() { close(finished); <-joined }()
	go func() {
		defer close(joined)
		select {
		case <-ctx.Done():
		case <-finished:
			return
		}
		cancelRequest, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// ACP writes can block independently of their context. Closing the process
		// at the deadline releases both the prompt and cancellation writes.
		abort := context.AfterFunc(cancelRequest, func() {
			stop()
			_ = process.Close()
		})
		defer abort()
		_ = conn.Cancel(cancelRequest, acp.CancelNotification{SessionId: request.SessionId})
		select {
		case <-finished:
		case <-cancelRequest.Done():
			stop()
			_ = process.Close()
		}
	}()
	return conn.Prompt(promptCtx, request)
}

// Cancel requests cancellation without waiting. It is safe in an event handler.
// Inspect Run for the actual outcome. Only turns on this client are addressable.
func (c *Client) Cancel(ctx context.Context, ref SessionRef) error {
	_, err := c.requestCancel(ctx, ref)
	return err
}

func (c *Client) requestCancel(ctx context.Context, ref SessionRef) (*activeRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, failure("cancel agent turn", sandbox.ErrState, sandbox.NotDispatched, err)
	}
	c.mu.Lock()
	var active *activeRun
	for turn := range c.active {
		if turn.ref.SessionID == ref.SessionID && ref.SessionID != "" && sameSandbox(turn.ref.Sandbox, ref.Sandbox) {
			active = turn
			break
		}
	}
	c.mu.Unlock()
	if active == nil {
		return nil, failure("cancel agent turn", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
	}
	active.cancel()
	return active, nil
}

// CancelAndWait waits for confirmation from the selected turn. Never call it
// from that turn's callbacks. A timeout leaves the remote outcome unknown.
func (c *Client) CancelAndWait(ctx context.Context, ref SessionRef) error {
	active, err := c.requestCancel(ctx, ref)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return failure("confirm agent cancellation", sandbox.ErrUnknown, sandbox.Unknown, ctx.Err())
	case <-active.done:
		if active.stopReason == acp.StopReasonCancelled {
			return nil
		}
		if active.err != nil {
			return active.err
		}
		return failure("confirm agent cancellation", sandbox.ErrState, sandbox.Confirmed, nil)
	}
}

// DeleteSandbox destroys the entire sandbox, including all sessions and files.
// Active turns and concurrent deletes on this client return ErrConflict.
// Coordinate deletion across separate clients in the application.
func (c *Client) DeleteSandbox(ctx context.Context, ref sandbox.SandboxRef) error {
	deletion := &activeRun{exclusive: true}
	if err := c.reserve(deletion, SessionRef{Sandbox: ref}); err != nil {
		return err
	}
	defer func() { c.mu.Lock(); delete(c.active, deletion); c.mu.Unlock() }()
	c.discardSandbox(ref)
	if err := c.provider.Delete(ctx, ref); err != nil {
		return err
	}
	c.mu.Lock()
	for process := range c.processes {
		if sameSandbox(process.ref, ref) {
			delete(c.processes, process)
		}
	}
	c.mu.Unlock()
	return nil
}

func failure(op string, kind error, outcome sandbox.Outcome, cause error) error {
	return &sandbox.Error{Op: op, Kind: kind, Outcome: outcome, Cause: cause}
}

func launchError(err error) error {
	var classified *sandbox.Error
	if errors.As(err, &classified) && classified.Kind != nil {
		return failure("configure agent harness", classified.Kind, sandbox.NotDispatched, err)
	}
	for _, kind := range []error{sandbox.ErrUnsupported, sandbox.ErrAuth, sandbox.ErrNotFound, sandbox.ErrState, sandbox.ErrTemporary, sandbox.ErrRateLimit, sandbox.ErrUnknown, sandbox.ErrConflict, sandbox.ErrStale} {
		if errors.Is(err, kind) {
			return failure("configure agent harness", kind, sandbox.NotDispatched, err)
		}
	}
	return failure("configure agent harness", sandbox.ErrInvalid, sandbox.NotDispatched, err)
}

func protocolError(op string, outcome sandbox.Outcome, err error) error {
	kind := sandbox.ErrUnknown
	var remote *acp.RequestError
	if errors.As(err, &remote) {
		switch remote.Code {
		case -32000:
			kind = sandbox.ErrAuth
		case -32002:
			kind = sandbox.ErrNotFound
		case -32601:
			kind = sandbox.ErrUnsupported
		case -32602:
			kind = sandbox.ErrInvalid
		}
	}
	// Remote errors may include raw credentials in message/data.
	return failure(op, kind, outcome, nil)
}
