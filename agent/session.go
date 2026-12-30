// Package agent runs a conversation in an existing Enclave workspace.
package agent

import (
	"cmp"
	"context"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave"
	runner "github.com/kelindar/enclave/internal/agent"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Config describes an installed worker. The default is enclave-eino in /tmp.
// Keep maps, slices and credential sources stable while the session is open.
// Credential sources are consulted on each turn.
type Config struct {
	Dir    string
	Worker []string
	// ACP selects a generic ACP executable instead of the Eino protocol extensions.
	ACP                  bool
	Model                Model
	Instructions         string
	LocalTools           []string
	MaxSteps             int
	Temperature          *float32
	MCP                  []MCPServer
	Outbound             []Credential
	Permission           func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	IdleTimeout          time.Duration
	MinimumTokenValidity time.Duration
}

// Turn carries structured prompt content and optional authoritative history.
// A non-nil History selects caller-owned history for this and all future Eino turns.
type Turn struct {
	ID      string
	Input   []acp.ContentBlock
	History []*schema.Message
}

// Session owns its worker connection. Use one session at a time per sandbox
// when using sandbox-wide outbound credentials. Close it after the last turn.
type Session struct {
	session  *runner.Session
	defaults runner.Request
}

// New starts a conversation on its first turn.
func New(box *enclave.Sandbox, c Config) (*Session, error) {
	return connect(box, c, nil)
}

// Open resumes a saved conversation on its next turn. For Eino supply the
// saved transcript in the first Turn, even when the worker is warm.
func Open(box *enclave.Sandbox, ref Ref, c Config) (*Session, error) {
	if box == nil || ref.SessionID == "" || ref.Sandbox != box.Ref() {
		return nil, driver.Invalid("bind agent session")
	}
	return connect(box, c, &ref)
}

func connect(box *enclave.Sandbox, c Config, ref *Ref) (*Session, error) {
	if box == nil || box.Ref().ID == "" {
		return nil, driver.Invalid("bind agent session")
	}
	p := driver.ProviderOf(box)
	dir := cmp.Or(c.Dir, "/tmp")
	cmd := driver.Command{Argv: c.Worker, Dir: dir}
	if cmd.Argv == nil && !c.ACP {
		cmd.Argv = []string{"enclave-eino"}
	}
	if err := driver.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	req := c.request()
	launch, err := runner.WorkerLaunch(cmd, req, c.ACP)
	if err != nil {
		return nil, err
	}
	client, err := runner.New(p, runner.Config{
		Cwd: dir, Launch: launch,
		MinimumTokenValidity: c.MinimumTokenValidity,
		ProcessIdleTimeout:   c.IdleTimeout,
	})
	if err != nil {
		return nil, err
	}
	if ref == nil {
		return &Session{session: client.NewSession(box.Ref()), defaults: req}, nil
	}
	session, err := client.OpenSession(*ref)
	if err != nil {
		return nil, err
	}
	return &Session{session: session, defaults: req}, nil
}

func (c Config) request() runner.Request {
	req := runner.Request{
		Model:      runner.ModelConfig{Name: c.Model.Name, BaseURL: c.Model.BaseURL, Auth: c.Model.Auth.binding()},
		Settings:   runner.EinoSettings{Instructions: c.Instructions, LocalTools: c.LocalTools, MaxSteps: c.MaxSteps, Temperature: c.Temperature},
		Permission: c.Permission,
	}
	for _, server := range c.MCP {
		req.MCPServers = append(req.MCPServers, runner.MCPServer{Server: server.Server, Auth: server.Auth.binding()})
	}
	if c.Outbound != nil {
		req.Outbound = make([]runner.EndpointCredential, len(c.Outbound))
		for i, auth := range c.Outbound {
			auth.External = true
			req.Outbound[i] = auth.binding()
		}
	}
	return req
}

// Ref includes the session ID once SessionReady has been emitted.
func (s *Session) Ref() Ref { return s.session.Ref() }

// Run sends a text prompt. A nil callback discards events.
func (s *Session) Run(ctx context.Context, prompt string, emit func(Event) error) (Result, error) {
	return s.Turn(ctx, Turn{Input: []acp.ContentBlock{acp.TextBlock(prompt)}}, emit)
}

// Turn accepts ACP content, including attachments. Persist SessionReady
// synchronously before returning from emit. Cancel via ctx. Do not replay
// uncertain outcomes. Keep inputs immutable until return. In local history mode, returned
// messages are shared with the session and must remain immutable.
func (s *Session) Turn(ctx context.Context, t Turn, emit func(Event) error) (Result, error) {
	req := s.defaults
	req.TurnID, req.Input, req.History = t.ID, t.Input, t.History
	return s.session.Run(ctx, req, emit)
}

// Close releases local worker resources. The remote sandbox survives.
func (s *Session) Close() error { return s.session.CloseClient() }
