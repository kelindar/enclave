package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/cloudwego/eino/components/tool"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

const workerName = "enclave-eino"

// Set by the release build. The wire major is negotiated separately.
var workerVersion = "dev"

type worker struct {
	mu       sync.Mutex
	sessions map[acp.SessionId]*session
	peer     *acp.AgentSideConnection
}

type session struct {
	mu      sync.Mutex
	workDir string
	mcp     []mcpConnection
	tools   []tool.BaseTool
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
		AgentInfo:       &acp.Implementation{Name: workerName, Version: workerVersion},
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

func (w *worker) NewSession(ctx context.Context, req acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	ctx, err := turnContext(ctx, req.Meta)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	if !filepath.IsAbs(req.Cwd) {
		return acp.NewSessionResponse{}, errors.New("absolute cwd is required")
	}
	id := acp.SessionId("eino-" + rand.Text())
	if err := w.open(ctx, id, req.Cwd, req.McpServers); err != nil {
		return acp.NewSessionResponse{}, err
	}
	return acp.NewSessionResponse{SessionId: id}, nil
}

func (w *worker) ResumeSession(ctx context.Context, req acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	ctx, err := turnContext(ctx, req.Meta)
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	if req.SessionId == "" || !filepath.IsAbs(req.Cwd) {
		return acp.ResumeSessionResponse{}, errors.New("session ID and absolute cwd are required")
	}
	if w.lookup(req.SessionId) != nil {
		return acp.ResumeSessionResponse{}, nil
	}
	return acp.ResumeSessionResponse{}, w.open(ctx, req.SessionId, req.Cwd, req.McpServers)
}

func (w *worker) lookup(id acp.SessionId) *session {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sessions[id]
}

func (w *worker) open(ctx context.Context, id acp.SessionId, cwd string, servers []acp.McpServer) error {
	s, err := newSession(ctx, cwd, servers)
	if err != nil {
		return protocolError(err)
	}

	// Another resume can finish while MCP connects.
	w.mu.Lock()
	existing := w.sessions[id]
	if existing == nil {
		w.sessions[id] = s
	}
	w.mu.Unlock()
	if existing != nil {
		s.close()
	}
	return nil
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

func (w *worker) CloseSession(_ context.Context, req acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	w.delete(req.SessionId)
	return acp.CloseSessionResponse{}, nil
}

func (w *worker) DeleteSession(_ context.Context, req acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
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
	s := w.sessions[id]
	delete(w.sessions, id)
	w.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (w *worker) close() {
	w.mu.Lock()
	sessions := w.sessions
	w.sessions = make(map[acp.SessionId]*session)
	w.mu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

func (s *session) close() {
	for _, conn := range s.mcp {
		if err := conn.session.Close(); err != nil {
			slog.Debug("MCP session close failed", "server", conn.name)
		}
	}
}
