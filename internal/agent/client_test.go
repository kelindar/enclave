package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type fixtureProvider struct {
	sandbox.Provider
	created, prompts                      atomic.Int32
	opened, initialized, resumed, deleted atomic.Int32
	load                                  bool
	disconnect                            bool
	block                                 bool
	blockSession                          string
	dispatched                            chan struct{}
	serverMCP                             chan json.RawMessage
	requestHook                           func(json.RawMessage, sandbox.Command) error
	wrap                                  func(sandbox.Process) sandbox.Process
	status                                func(context.Context) (sandbox.Status, error)
	eino                                  bool
	workerCaps                            map[string]any
	prompt                                chan json.RawMessage
	messages                              []*schema.Message
	sendMessages                          bool
}

var fixtureRef = sandbox.SandboxRef{Provider: "fixture", ID: "sandbox"}

func (p *fixtureProvider) Create(context.Context, sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	p.created.Add(1)
	return fixtureRef, nil
}
func (p *fixtureProvider) Delete(context.Context, sandbox.SandboxRef) error {
	p.deleted.Add(1)
	return nil
}
func (p *fixtureProvider) Status(ctx context.Context, _ sandbox.SandboxRef) (sandbox.Status, error) {
	if p.status != nil {
		return p.status(ctx)
	}
	return sandbox.Status{State: sandbox.Running}, nil
}
func (p *fixtureProvider) OpenProcess(_ context.Context, _ sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	p.opened.Add(1)
	client, server := net.Pipe()
	base := &fixtureProcess{Conn: client, done: make(chan struct{})}
	process := sandbox.Process(base)
	if p.wrap != nil {
		process = p.wrap(process)
	}
	go func() {
		p.serve(server, cmd)
		if base.eof.Load() && !p.disconnect {
			base.exited = true
		}
		close(base.done)
	}()
	return process, nil
}

type fixtureProcess struct {
	net.Conn
	done   chan struct{}
	eof    atomic.Bool
	exited bool
}

type fixtureStdin struct{ *fixtureProcess }

func (p fixtureStdin) Close() error {
	p.eof.Store(true)
	return p.Conn.Close()
}

func (p *fixtureProcess) Stdin() io.WriteCloser { return fixtureStdin{p} }
func (p *fixtureProcess) Stdout() io.Reader     { return p.Conn }
func (p *fixtureProcess) Stderr() io.Reader     { return strings.NewReader("diagnostics") }
func (p *fixtureProcess) Wait() (sandbox.Result, error) {
	<-p.done
	if p.exited {
		return sandbox.Result{ExitCode: new(0)}, nil
	}
	return sandbox.Result{}, sandbox.ErrUnknown
}

func (p *fixtureProvider) serve(conn net.Conn, cmd sandbox.Command) {
	defer conn.Close()
	decoder, encoder := json.NewDecoder(bufio.NewReader(conn)), json.NewEncoder(conn)
	var pending json.RawMessage
	var sessionParams json.RawMessage
	sessionID := cmd.Env["FIXTURE_SESSION_ID"]
	if sessionID == "" {
		sessionID = "native"
	}
	for {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if decoder.Decode(&request) != nil {
			return
		}
		respond := func(id json.RawMessage, result any) bool {
			return encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) == nil
		}
		notify := func(text string) bool {
			return encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": acp.SessionNotification{SessionId: acp.SessionId(sessionID), Update: acp.UpdateAgentMessageText(text)}}) == nil
		}
		switch request.Method {
		case "initialize":
			p.initialized.Add(1)
			caps := map[string]any{"mcpCapabilities": map[string]any{"http": true}, "loadSession": p.load}
			if !p.load || p.eino {
				caps["sessionCapabilities"] = map[string]any{"resume": map[string]any{}}
			}
			response := map[string]any{"protocolVersion": 1, "agentCapabilities": caps}
			if p.eino {
				worker := p.workerCaps
				if worker == nil {
					worker = map[string]any{"major": 1, "turn_id": true, "tool_events": true}
				}
				response["agentInfo"] = map[string]any{"name": "fixture", "version": "1.0.7"}
				response["_meta"] = map[string]any{"enclave.dev/eino": true, "enclave.dev/worker": worker}
			}
			if !respond(request.ID, response) {
				return
			}
		case "session/new", "session/resume", "session/load":
			if request.Method != "session/new" {
				p.resumed.Add(1)
			}
			sessionParams = request.Params
			if p.serverMCP != nil {
				p.serverMCP <- request.Params
			}
			if request.Method == "session/load" && !notify("historical") {
				return
			}
			if request.Method == "session/new" {
				if !respond(request.ID, map[string]any{"sessionId": sessionID}) {
					return
				}
			} else if !respond(request.ID, map[string]any{}) {
				return
			}
		case "session/prompt":
			p.prompts.Add(1)
			if p.eino {
				select {
				case p.prompt <- append(json.RawMessage(nil), request.Params...):
				default:
				}
				if sessionID == p.blockSession {
					pending = request.ID
					close(p.dispatched)
					continue
				}
				if !notify("ok") {
					return
				}
				result := map[string]any{"stopReason": "end_turn"}
				if p.sendMessages {
					messages := p.messages
					if messages == nil {
						messages = []*schema.Message{{Role: schema.User, Content: "current"}, {Role: schema.Assistant, Content: "ok"}}
					}
					result["_meta"] = map[string]any{"enclave.dev/eino": map[string]any{"messages": messages}}
				}
				if !respond(request.ID, result) {
					return
				}
				continue
			}
			if p.requestHook != nil {
				if err := p.requestHook(sessionParams, cmd); err != nil {
					// A real worker stays connected after responding. EOF can race ACP error delivery.
					if encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32000, "message": "authentication failed"}}) != nil {
						return
					}
					continue
				}
			}
			if p.dispatched != nil {
				close(p.dispatched)
			}
			if !notify("hello") {
				return
			}
			if p.disconnect {
				return
			}
			if p.block {
				pending = request.ID
				continue
			}
			if !notify(" world") || !respond(request.ID, map[string]any{"stopReason": "end_turn"}) {
				return
			}
		case "session/cancel":
			if pending != nil {
				result := map[string]any{"stopReason": "cancelled"}
				if p.eino {
					result["_meta"] = map[string]any{"enclave.dev/eino": map[string]any{"messages": []*schema.Message{schema.UserMessage("cancelled"), schema.AssistantMessage("", []schema.ToolCall{{ID: "unfinished", Function: schema.FunctionCall{Name: "lookup"}}})}}}
				}
				if !respond(pending, result) {
					return
				}
				pending = nil
			}
		default:
			return
		}
	}
}

func TestRunContinuation(t *testing.T) {
	for _, load := range []bool{false, true} {
		p := &fixtureProvider{load: load}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var events []EventType
		input := []acp.ContentBlock{acp.TextBlock("prompt")}
		result, err := reusableClient(t, p, 0).Run(ctx, Request{Input: input}, func(event Event) error {
			events = append(events, event.Type)
			if event.Type == SessionReady {
				require.Zero(t, p.prompts.Load())
				require.Equal(t, "native", event.Session.SessionID)
			}
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, []EventType{SessionReady, SessionUpdate, SessionUpdate, TurnCompleted}, events)
		serialized, err := json.Marshal(result.Session)
		require.NoError(t, err)
		var saved SessionRef
		require.NoError(t, json.Unmarshal(serialized, &saved))
		next, err := reusableClient(t, p, 0).Run(ctx, Request{Session: &saved, Input: input}, nil)
		require.NoError(t, err)
		require.Equal(t, saved, next.Session)
		require.Len(t, next.Output, 2)
		require.Equal(t, "hello", next.Output[0].Text.Text)
		require.Equal(t, int32(1), p.created.Load())
		require.Equal(t, int32(2), p.prompts.Load())
		cancel()
	}
}

func TestRunFailure(t *testing.T) {
	p := &fixtureProvider{}
	result, err := reusableClient(t, p, 0).Run(t.Context(), Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}, func(Event) error { return errors.New("persist failed") })
	require.Error(t, err)
	require.Equal(t, "native", result.Session.SessionID)
	require.Zero(t, p.prompts.Load())
}

func TestCancel(t *testing.T) {
	for _, tc := range []struct {
		name        string
		idleTimeout time.Duration
		blocked     bool
	}{
		{name: "confirmed"},
		{name: "confirmed with reuse", idleTimeout: time.Minute},
		{name: "blocked write", blocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			p := &fixtureProvider{block: true, dispatched: entered}
			if tc.blocked {
				p.dispatched = nil
				p.requestHook = func(json.RawMessage, sandbox.Command) error { close(entered); <-release; return nil }
			}
			client := reusableClient(t, p, tc.idleTimeout)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := client.Run(ctx, Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}, nil)
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("prompt not dispatched")
			}
			ref := SessionRef{Sandbox: fixtureRef, SessionID: "native"}
			if tc.blocked {
				cancel()
			} else {
				require.NoError(t, client.CancelAndWait(ctx, ref))
			}
			select {
			case err := <-done:
				if tc.blocked {
					require.ErrorIs(t, err, sandbox.ErrUnknown)
					var failure *sandbox.Error
					require.ErrorAs(t, err, &failure)
					require.Equal(t, sandbox.Unknown, failure.Outcome)
				} else {
					require.NoError(t, err)
				}
			case <-time.After(7 * time.Second):
				t.Fatal("cancellation did not terminate")
			}
			require.Nil(t, idleSession(t, client, ref))
		})
	}
}

func TestNewRequiresLaunch(t *testing.T) {
	_, err := New(&fixtureProvider{}, Config{Cwd: "/workspace"})
	require.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestLaunchErrorClassification(t *testing.T) {
	for _, kind := range []error{sandbox.ErrUnsupported, sandbox.ErrTemporary, sandbox.ErrAuth} {
		p := &fixtureProvider{}
		client, err := New(p, Config{Cwd: "/workspace", Launch: Launch{Start: func(context.Context, sandbox.Provider, sandbox.SandboxRef, ModelConfig, Token) (sandbox.Command, error) {
			return sandbox.Command{}, &sandbox.Error{Op: "configure", Kind: kind, Cause: errors.New("sensitive details")}
		}}})
		require.NoError(t, err)
		result, err := client.Run(t.Context(), Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}, nil)
		require.ErrorIs(t, err, kind)
		require.Equal(t, SessionRef{Sandbox: fixtureRef}, result.Session)
		require.NoError(t, client.DeleteSandbox(t.Context(), result.Session.Sandbox))
		require.Equal(t, int32(1), p.deleted.Load())
		require.NotErrorIs(t, err, sandbox.ErrInvalid)
		require.NotContains(t, err.Error(), "sensitive details")
		var failure *sandbox.Error
		require.ErrorAs(t, err, &failure)
		require.Equal(t, kind, failure.Kind)
		require.Equal(t, sandbox.NotDispatched, failure.Outcome)
	}
}

func TestCancelRecovery(t *testing.T) {
	entered := make(chan struct{})
	p := &fixtureProvider{status: func(ctx context.Context) (sandbox.Status, error) {
		close(entered)
		<-ctx.Done()
		return sandbox.Status{}, ctx.Err()
	}}
	client := reusableClient(t, p, 0)
	ref := SessionRef{Sandbox: fixtureRef, SessionID: "native"}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.Run(ctx, Request{Session: &ref, Input: []acp.ContentBlock{acp.TextBlock("prompt")}}, nil)
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("sandbox recovery not reached")
	}
	require.ErrorIs(t, client.CancelAndWait(ctx, ref), context.Canceled)
	require.ErrorIs(t, <-done, context.Canceled)
	require.Zero(t, p.prompts.Load())
}

func TestPreflightBeforeProvision(t *testing.T) {
	p := &fixtureProvider{status: func(context.Context) (sandbox.Status, error) {
		t.Fatal("unexpected status lookup")
		return sandbox.Status{}, nil
	}}
	c := reusableClient(t, p, 0)
	opts := sandbox.CreateOptions{RequestID: "new"}
	ref := SessionRef{Sandbox: fixtureRef, SessionID: "native"}
	for _, req := range []Request{
		{Session: &ref, Sandbox: &fixtureRef}, {Create: opts, Session: &ref}, {Create: opts, Sandbox: &fixtureRef},
		{Model: ModelConfig{Name: "missing URL"}}, {Model: ModelConfig{BaseURL: "https://model.example"}},
		{Model: ModelConfig{Name: "m", BaseURL: "invalid"}},
		{Model: ModelConfig{Name: " ", BaseURL: "https://model.example", Auth: EndpointCredential{Delivery: External, Source: tokenSource(func(context.Context) (Token, error) { t.Fatal("resolved token"); return Token{}, nil })}}},
	} {
		req.Input = []acp.ContentBlock{acp.TextBlock("test")}
		_, err := c.Run(t.Context(), req, nil)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		var apiErr *sandbox.Error
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, sandbox.NotDispatched, apiErr.Outcome)
	}
	require.Zero(t, p.created.Load())
	require.Zero(t, p.opened.Load())
}

func TestCallbackCancellation(t *testing.T) {
	for _, when := range []EventType{SessionReady, SessionUpdate} {
		t.Run(string(when), func(t *testing.T) {
			p := &fixtureProvider{block: true}
			c := reusableClient(t, p, 0)
			ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			var ref SessionRef
			result, err := c.Run(ctx, Request{Input: []acp.ContentBlock{acp.TextBlock("test")}}, func(event Event) error {
				if event.Type == SessionReady {
					ref = *event.Session
					event.Session.SessionID = "changed"
					if e := c.DeleteSandbox(ctx, ref.Sandbox); !isConflict(e) {
						return sandbox.ErrState
					}
					expired, cancel := context.WithCancel(ctx)
					cancel()
					if c.Cancel(expired, ref) == nil {
						return sandbox.ErrState
					}
				}
				if event.Type == when {
					return c.Cancel(ctx, ref)
				}
				return nil
			})
			require.NoError(t, ctx.Err())
			require.Zero(t, p.deleted.Load())
			if when == SessionReady {
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, p.prompts.Load())
			} else {
				require.NoError(t, err)
				require.Equal(t, acp.StopReasonCancelled, result.StopReason)
			}
		})
	}
}

func isConflict(err error) bool {
	e, ok := err.(*sandbox.Error)
	return ok && e.Kind == sandbox.ErrConflict && e.Outcome == sandbox.NotDispatched
}

type deletingProvider struct {
	*headerFixtureProvider
	entered, release chan struct{}
}

func (p *deletingProvider) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	if p.deleted.Add(1) == 1 {
		close(p.entered)
		select {
		case <-p.release:
			return sandbox.ErrTemporary
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestDeleteAdmission(t *testing.T) {
	p := &deletingProvider{&headerFixtureProvider{fixtureProvider: &fixtureProvider{}}, make(chan struct{}), make(chan struct{})}
	c := reusableClient(t, p, 0)
	record := &processRetirement{ref: fixtureRef, required: true, unresolved: true}
	c.processes[record] = struct{}{}
	done := make(chan error, 1)
	go func() { done <- c.DeleteSandbox(t.Context(), fixtureRef) }()
	select {
	case <-p.entered:
	case <-time.After(time.Second):
		t.Fatal("delete not started")
	}
	alias := fixtureRef
	alias.Name = "alternate"
	require.True(t, isConflict(c.DeleteSandbox(t.Context(), alias)))
	req := Request{Sandbox: &alias, Input: []acp.ContentBlock{acp.TextBlock("test")}}
	_, err := c.Run(t.Context(), req, nil)
	require.True(t, isConflict(err))
	alias.ID = "other"
	_, err = c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	close(p.release)
	require.ErrorIs(t, <-done, sandbox.ErrTemporary)
	require.ErrorIs(t, c.checkRetirements(fixtureRef), sandbox.ErrState)
	require.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
	require.NoError(t, c.checkRetirements(fixtureRef))
}

type lostStart struct{ *fixtureProvider }

func (p lostStart) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	return nil, &sandbox.Error{Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
}

func TestSkipRetirementTracking(t *testing.T) {
	for _, p := range []Provider{lostStart{&fixtureProvider{}}, &fixtureProvider{disconnect: true}, &immutableFixture{fixtureProvider: &fixtureProvider{disconnect: true}}} {
		c := reusableClient(t, p, 0)
		for _, id := range []string{"one", "two"} {
			ref := fixtureRef
			ref.ID = id
			_, err := c.Run(t.Context(), Request{Sandbox: &ref, Input: []acp.ContentBlock{acp.TextBlock("test")}}, nil)
			require.Error(t, err)
		}
		c.mu.Lock()
		records := len(c.processes)
		c.mu.Unlock()
		require.Zero(t, records)
	}
}

func TestUnconfirmedProcessRecords(t *testing.T) {
	for _, p := range []Provider{lostStart{&fixtureProvider{}}, &fixtureProvider{disconnect: true}} {
		mutable := struct {
			Provider
			sandbox.HeaderUpdater
		}{p, &headerFixtureProvider{}}
		c := reusableClient(t, mutable, 0)
		for range 12 {
			_, err := c.Run(t.Context(), Request{Sandbox: &fixtureRef, Input: []acp.ContentBlock{acp.TextBlock("test")}}, nil)
			require.Error(t, err)
		}
		require.Eventually(t, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			for record := range c.processes {
				return len(c.processes) == 1 && record.unresolved
			}
			return false
		}, time.Second, time.Millisecond)
		require.ErrorIs(t, c.prepareHeaderUpdate(&activeRun{}, fixtureRef, headerKey(map[string]map[string]string{})), sandbox.ErrState)
		require.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
		require.NoError(t, c.checkRetirements(fixtureRef))
	}
}
