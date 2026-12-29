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
	Worker enclave.Command
	// ACP selects a generic ACP executable instead of the Eino protocol extensions.
	ACP                  bool
	Model                Model
	Settings             Settings
	MCPServers           []MCPServer
	Outbound             []Credential
	Permission           func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	IdleTimeout          time.Duration
	MinimumTokenValidity time.Duration
}

// Turn carries structured prompt content and optional authoritative history.
// A non-nil History replaces the local transcript for this turn.
type Turn struct {
	ID      string
	Input   []acp.ContentBlock
	History []*schema.Message
}

// Session owns its worker connection. Use one session at a time per sandbox
// when using sandbox-wide outbound credentials. Close it after the last turn.
type Session struct {
	client  *runner.Client
	session *runner.Session
	config  Config
}

// New starts a conversation on its first turn.
func New(box *enclave.Sandbox, c Config) (*Session, error) {
	return connect(box, c, nil)
}

// Open resumes a saved conversation on its next turn. For Eino supply the
// saved transcript in the first RunTurn, even when the worker is warm.
func Open(box *enclave.Sandbox, ref Ref, c Config) (*Session, error) {
	if box == nil || ref.SessionID == "" || ref.Sandbox != box.Ref() {
		return nil, enclave.ErrInvalid
	}
	return connect(box, c, &ref)
}

func connect(box *enclave.Sandbox, c Config, ref *Ref) (*Session, error) {
	if box == nil || box.Ref().ID == "" {
		return nil, enclave.ErrInvalid
	}
	p := driver.ProviderOf(box)
	dir := cmp.Or(c.Dir, "/tmp")
	cmd := c.Worker
	if cmd.Argv == nil && !c.ACP {
		cmd.Argv = []string{"enclave-eino"}
	}
	cmd.Dir = cmp.Or(cmd.Dir, dir)
	if err := driver.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	launch := runner.EinoLaunch(cmd)
	if c.ACP {
		if c.Model != (Model{}) || c.Settings.Instructions != "" || c.Settings.MaxSteps != 0 || c.Settings.Temperature != nil || len(c.Settings.LocalTools) > 0 {
			return nil, enclave.ErrUnsupported
		}
		launch = runner.Launch{Start: func(context.Context, driver.Provider, enclave.Ref, runner.ModelConfig, runner.Token) (enclave.Command, error) {
			return cmd, nil
		}}
	}
	client, err := runner.New(p, runner.Config{
		Cwd: dir, Launch: launch,
		MinimumTokenValidity: c.MinimumTokenValidity,
		ProcessIdleTimeout:   c.IdleTimeout,
	})
	if err != nil {
		return nil, err
	}
	s := &Session{client: client, config: c}
	if ref == nil {
		s.session = client.NewSession(box.Ref())
	} else {
		s.session, err = client.OpenSession(*ref)
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Ref includes the session ID once SessionReady has been emitted.
func (s *Session) Ref() Ref { return s.session.Ref() }

// Run sends a text prompt. A nil callback discards events.
func (s *Session) Run(ctx context.Context, prompt string, emit func(Event) error) (Result, error) {
	return s.RunTurn(ctx, Turn{Input: []acp.ContentBlock{acp.TextBlock(prompt)}}, emit)
}

// RunTurn accepts ACP content, including attachments. Persist SessionReady
// synchronously before returning from emit. Cancel via ctx. Do not replay
// uncertain outcomes. Keep input and returned messages immutable while in use.
func (s *Session) RunTurn(ctx context.Context, t Turn, emit func(Event) error) (Result, error) {
	c := s.config
	return s.session.Run(ctx, runner.Request{
		TurnID: t.ID, Input: t.Input, History: t.History,
		Settings: c.Settings, Model: c.Model, MCPServers: c.MCPServers,
		Outbound: c.Outbound, Permission: c.Permission,
	}, emit)
}

// Close releases local worker resources. The remote sandbox survives.
func (s *Session) Close() error { return s.client.Close() }
