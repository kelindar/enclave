package main

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

// Set by the release build. The wire major is negotiated separately.
var workerVersion = "dev"

type worker struct {
	mu       sync.Mutex
	sessions map[string]*session
	peer     atomic.Pointer[acp.AgentSideConnection]
}

type session struct {
	mu      sync.Mutex
	workDir string
	mcp     []*mcpConnection
}

func (w *worker) Initialize(_ context.Context, req acp.InitializeRequest) (acp.InitializeResponse, error) {
	version := req.ProtocolVersion
	if version == 0 || version > acp.ProtocolVersionNumber {
		version = acp.ProtocolVersionNumber
	}
	meta, err := acp.NewMeta(map[string]any{einowire.Key: true, einowire.WorkerKey: einowire.Capabilities{Major: einowire.Major, TurnID: true, ToolEvents: true}})
	if err != nil {
		return acp.InitializeResponse{}, err
	}
	return acp.InitializeResponse{
		ProtocolVersion: version,
		AgentInfo:       &acp.Implementation{Name: "enclave-eino", Version: workerVersion},
		AuthMethods:     []acp.AuthMethod{},
		Meta:            meta,
		AgentCapabilities: acp.AgentCapabilities{
			PromptCapabilities: acp.PromptCapabilities{Image: true},
			McpCapabilities:    acp.McpCapabilities{Http: true, Sse: true},
			SessionCapabilities: acp.SessionCapabilities{
				Resume: &acp.SessionResumeCapabilities{},
			},
		},
	}, nil
}

func (w *worker) NewSession(ctx context.Context, req acp.NewSessionRequest) (_ acp.NewSessionResponse, err error) {
	defer func() { err = protocolError(err) }()
	ctx, err = turnContext(ctx, req.Meta)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	if !filepath.IsAbs(req.Cwd) {
		return acp.NewSessionResponse{}, errors.New("absolute cwd is required")
	}
	conn, err := w.connectMCP(ctx, req.McpServers)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	id := "eino-" + rand.Text()
	s := &session{workDir: req.Cwd, mcp: conn}
	w.mu.Lock()
	w.sessions[id] = s
	w.mu.Unlock()
	return acp.NewSessionResponse{SessionId: acp.SessionId(id)}, nil
}

func (w *worker) ResumeSession(ctx context.Context, req acp.ResumeSessionRequest) (_ acp.ResumeSessionResponse, err error) {
	defer func() { err = protocolError(err) }()
	ctx, err = turnContext(ctx, req.Meta)
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	if req.SessionId == "" || !filepath.IsAbs(req.Cwd) {
		return acp.ResumeSessionResponse{}, errors.New("session ID and absolute cwd are required")
	}
	w.mu.Lock()
	_, ok := w.sessions[string(req.SessionId)]
	w.mu.Unlock()
	if !ok {
		connections, err := w.connectMCP(ctx, req.McpServers)
		if err != nil {
			return acp.ResumeSessionResponse{}, err
		}
		w.mu.Lock()
		w.sessions[string(req.SessionId)] = &session{workDir: req.Cwd, mcp: connections}
		w.mu.Unlock()
	}
	return acp.ResumeSessionResponse{}, nil
}

// The ACP SDK cancels the context of the registered prompt before calling this
// notification handler. Eino and the model/MCP requests share that context.
func (w *worker) Cancel(context.Context, acp.CancelNotification) error { return nil }

func (w *worker) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, acp.NewMethodNotFound("authenticate")
}

func (w *worker) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound("logout")
}

func (w *worker) CloseSession(ctx context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	w.delete(req.SessionId)
	return acp.CloseSessionResponse{}, nil
}

func (w *worker) DeleteSession(ctx context.Context, req acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	w.delete(req.SessionId)
	return acp.DeleteSessionResponse{}, nil
}

func (w *worker) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, acp.NewMethodNotFound("session/list")
}

func (w *worker) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, acp.NewMethodNotFound("session/set_config_option")
}

func (w *worker) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, acp.NewMethodNotFound("session/set_mode")
}

func (w *worker) delete(id acp.SessionId) {
	w.mu.Lock()
	s := w.sessions[string(id)]
	delete(w.sessions, string(id))
	w.mu.Unlock()
	if s == nil {
		return
	}
	for _, conn := range s.mcp {
		_ = conn.session.Close()
	}
}

func (w *worker) close() {
	w.mu.Lock()
	ids := make([]string, 0, len(w.sessions))
	for id := range w.sessions {
		ids = append(ids, id)
	}
	w.mu.Unlock()
	for _, id := range ids {
		w.delete(acp.SessionId(id))
	}
}
