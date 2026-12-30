// Package agent runs a conversation in an existing Enclave workspace.
package agent

import (
	"context"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave"
	runner "github.com/kelindar/enclave/internal/agent"
	driver "github.com/kelindar/enclave/internal/driver"
)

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

// Create starts a conversation on the first turn. The default worker is enclave-eino in /tmp.
func Create(box *enclave.Sandbox, opts ...Option) (*Session, error) {
	return connect(box, nil, opts)
}

// Open resumes a saved conversation. Supply its history on the first Eino Turn.
func Open(box *enclave.Sandbox, ref Ref, opts ...Option) (*Session, error) {
	if box == nil || ref.SessionID == "" || ref.Sandbox != box.Ref() {
		return nil, driver.Invalid("bind agent session")
	}
	return connect(box, &ref, opts)
}

func connect(box *enclave.Sandbox, ref *Ref, opts []Option) (*Session, error) {
	if box == nil || box.Ref().ID == "" {
		return nil, driver.Invalid("bind agent session")
	}
	c := options{cmd: driver.Command{Argv: []string{"enclave-eino"}, Dir: "/tmp"}}
	for _, apply := range opts {
		if apply == nil {
			return nil, driver.Invalid("nil agent option")
		}
		apply(&c)
	}
	// A name alone selects a model on the worker's existing endpoint.
	m := &c.req.Model
	if !c.generic && m.Name != "" && m.BaseURL == "" && m.Auth == (runner.EndpointCredential{}) {
		c.cmd.Env = map[string]string{"ENCLAVE_MODEL_NAME": m.Name}
		m.Name = ""
	}
	if !c.generic && runner.ValidateEino(*m) != nil {
		return nil, driver.Invalid("configure model name and endpoint")
	}
	if err := driver.ValidateCommand(c.cmd); err != nil {
		return nil, err
	}
	launch, err := runner.WorkerLaunch(c.cmd, c.req, c.generic)
	if err != nil {
		return nil, err
	}
	c.client.Cwd, c.client.Launch = c.cmd.Dir, launch
	client, err := runner.New(driver.ProviderOf(box), c.client)
	if err != nil {
		return nil, err
	}
	s := &Session{defaults: c.req}
	if ref == nil {
		s.session = client.NewSession(box.Ref())
	} else if s.session, err = client.OpenSession(*ref); err != nil {
		return nil, err
	}
	return s, nil
}

// Ref includes the session ID once SessionReady has been emitted.
func (s *Session) Ref() Ref { return s.session.Ref() }

// OnEvent receives ordered updates. Returning an error at SessionReady prevents dispatch.
type OnEvent func(Event) error

// Run sends a text prompt. Omit the handler to discard events.
func (s *Session) Run(ctx context.Context, prompt string, handlers ...OnEvent) (Result, error) {
	return s.Turn(ctx, Turn{Input: []acp.ContentBlock{acp.TextBlock(prompt)}}, handlers...)
}

// Turn accepts attachments and caller-owned history. Handlers run in order
// until one fails. Keep inputs and returned messages immutable.
func (s *Session) Turn(ctx context.Context, t Turn, handlers ...OnEvent) (Result, error) {
	req := s.defaults
	req.TurnID, req.Input, req.History = t.ID, t.Input, t.History
	if len(handlers) == 0 {
		return s.session.Run(ctx, req, nil)
	}
	return s.session.Run(ctx, req, func(e Event) error {
		for _, handle := range handlers {
			if handle == nil {
				continue
			}
			if err := handle(e); err != nil {
				return err
			}
		}
		return nil
	})
}

// Close releases local worker resources. The remote sandbox survives.
func (s *Session) Close() error { return s.session.CloseClient() }
