package agent

import (
	"context"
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
func (s *liveSession) SessionUpdate(ctx context.Context, update acp.SessionNotification) error {
	if turn := s.current.Load(); turn != nil {
		return turn.SessionUpdate(ctx, update)
	}
	return nil
}

func (s *liveSession) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if turn := s.current.Load(); turn != nil {
		return turn.RequestPermission(ctx, req)
	}
	return cancelledPermission(), nil
}

type liveSession struct {
	process       sandbox.Process
	stop          context.CancelFunc
	conn          *acp.ClientSideConnection
	current       atomic.Pointer[peer]
	caps          acp.AgentCapabilities
	eino          bool
	worker        einowire.Capabilities
	bindingExpiry time.Time
	key           [32]byte
	owner         *Client
	retirement    *processRetirement
	retireErr     error // checked separately from local close errors before credential replacement
	closeOnce     sync.Once
	closeErr      error
}

func (s *liveSession) validate(req Request, mcp []acp.McpServer, requireWorker bool) error {
	if err := validateTransports(mcp, s.caps.McpCapabilities); err != nil {
		return err
	}
	if err := validateContent(req.Input, s.caps.PromptCapabilities); err != nil {
		return err
	}
	switch {
	case !s.eino && !requireWorker && !requiresEino(req) && req.TurnID == "":
		return nil
	case !s.eino || s.worker.Major != einowire.Major || req.TurnID != "" && !s.worker.TurnID || len(req.Settings.LocalTools) > 0 && !s.worker.ToolEvents:
		return sandbox.Unsupported("incompatible Eino worker or missing feature")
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

func (c *Client) recordExit(record *processRetirement, confirmed bool) {
	if record == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if confirmed {
		delete(c.processes, record)
		return
	}
	// No further confirmation can arrive. Equivalent failures need only one
	// guard until the sandbox is deleted.
	for other := range c.processes {
		if other.unresolved && sameSandbox(other.ref, record.ref) && other.headers == record.headers {
			other.required = other.required || record.required
			delete(c.processes, record)
			return
		}
	}
	record.unresolved = true
}

func (s *liveSession) close(graceful bool) {
	s.closeOnce.Do(func() {
		defer s.stop()
		s.retireErr, s.closeErr = finishProcess(s, graceful && s.healthy())
	})
}

// EOF gives the harness a bounded opportunity to exit. Wait is independent of
// EOF and transport shutdown so late provider confirmation can clear the record.
func finishProcess(s *liveSession, graceful bool) (retireErr, closeErr error) {
	process, owner, retirement := s.process, s.owner, s.retirement
	exited := make(chan error, 1)
	go func() {
		result, err := process.Wait()
		confirmed := err == nil && result.ExitCode != nil
		owner.recordExit(retirement, confirmed)
		if !confirmed {
			exited <- failure("observe ACP process exit", sandbox.ErrUnknown, sandbox.Unknown, err)
			return
		}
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
	select {
	case retireErr = <-exited:
	case <-time.After(2 * time.Second):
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
		failure, ok := errors.AsType[*sandbox.Error](err)
		neverStarted := ok && (failure.Outcome == sandbox.NotDispatched || failure.Outcome == sandbox.Rejected)
		c.recordExit(record, neverStarted)
		return nil, err
	}
	closeSetup := context.AfterFunc(ctx, func() { _ = process.Close() })
	defer closeSetup()
	go func() { _, _ = io.Copy(io.Discard, process.Stderr()) }()
	session := &liveSession{process: process, stop: stop, owner: c, retirement: record}
	session.conn = acp.NewClientSideConnection(session, process.Stdin(), process.Stdout())
	session.conn.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() {
		if err != nil {
			session.close(false)
		}
	}()
	if err := session.initialize(ctx); err != nil {
		return nil, err
	}
	if err := session.validate(req, credentials.mcp, c.config.Launch.Eino); err != nil {
		return nil, err
	}
	if err := session.establish(ctx, req, credentials, ref, active); err != nil {
		return nil, err
	}
	return session, nil
}

func (s *liveSession) initialize(ctx context.Context) error {
	initialized, err := s.conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	if err != nil {
		return protocolError("initialize ACP", sandbox.NotDispatched, err)
	}
	if initialized.ProtocolVersion != 1 {
		return sandbox.Unsupported("negotiate ACP version")
	}
	s.caps = initialized.AgentCapabilities
	if err := initialized.Meta.Get(einowire.Key, &s.eino); err != nil {
		s.eino = false
	}
	if err := initialized.Meta.Get(einowire.WorkerKey, &s.worker); err != nil {
		s.worker = einowire.Capabilities{}
	}
	return nil
}

func (s *liveSession) establish(ctx context.Context, req Request, credentials resolvedCredentials, ref *SessionRef, active *activeRun) error {
	c := s.owner
	if err := credentials.checkValidity(c.config.MinimumTokenValidity); err != nil {
		return err
	}
	meta := einowire.TurnMeta(req.TurnID)
	if req.Session != nil {
		request := acp.ResumeSessionRequest{Meta: meta, Cwd: c.config.Cwd, SessionId: acp.SessionId(ref.SessionID), McpServers: credentials.mcp}
		switch {
		case s.caps.SessionCapabilities.Resume != nil:
			_, err := s.conn.ResumeSession(ctx, request)
			return protocolError("resume agent session", sandbox.NotDispatched, err)
		case s.caps.LoadSession:
			_, err := s.conn.LoadSession(ctx, acp.LoadSessionRequest(request))
			return protocolError("load agent session", sandbox.NotDispatched, err)
		default:
			return sandbox.Unsupported("continue agent session")
		}
	}
	created, err := s.conn.NewSession(ctx, acp.NewSessionRequest{Meta: meta, Cwd: c.config.Cwd, McpServers: credentials.mcp})
	if err != nil {
		return protocolError("create agent session", sandbox.NotDispatched, err)
	}
	if created.SessionId == "" || redactString(string(created.SessionId), credentials.secrets) != string(created.SessionId) {
		return failure("create agent session", sandbox.ErrUnknown, sandbox.NotDispatched, nil)
	}
	ref.SessionID = string(created.SessionId)
	return c.reserve(active, *ref)
}

// Local terminal and filesystem callbacks are deliberately not advertised: the
// harness manages its own remote workspace, never the SDK host filesystem.
func (*liveSession) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}
func (*liveSession) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound("elicitation/create")
}
func (*liveSession) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound("fs/read_text_file")
}
func (*liveSession) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound("fs/write_text_file")
}
func (*liveSession) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound("terminal/create")
}
func (*liveSession) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound("terminal/kill")
}
func (*liveSession) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound("terminal/output")
}
func (*liveSession) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound("terminal/release")
}
func (*liveSession) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound("terminal/wait_for_exit")
}
