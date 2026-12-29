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

type tokenSource func(context.Context) (Token, error)

func (f tokenSource) Token(ctx context.Context) (Token, error) { return f(ctx) }

func TestCredentialExpiresBeforeDispatch(t *testing.T) {
	p := &fixtureProvider{}
	expires := time.Now().Add(time.Second)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: EndpointCredential{Delivery: Internal, Source: tokenSource(func(context.Context) (Token, error) {
		return Token{Value: "dummy-token", ExpiresAt: expires}, nil
	})}}}}
	result, err := reusableClient(t, p, 0).Run(t.Context(), req, func(event Event) error {
		if event.Type == SessionReady {
			time.Sleep(time.Until(expires) + time.Millisecond)
		}
		return nil
	})
	require.ErrorIs(t, err, sandbox.ErrAuth)
	require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	require.Equal(t, "native", result.Session.SessionID)
	require.Zero(t, p.prompts.Load())
}

type headerFixtureProvider struct {
	*fixtureProvider
	headers      map[string]map[string]string
	updates      int
	ready        atomic.Bool
	beforeUpdate func()
}

func (p *headerFixtureProvider) Status(ctx context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	status, err := p.fixtureProvider.Status(ctx, ref)
	p.ready.Store(err == nil)
	return status, err
}

func (p *headerFixtureProvider) CreateWithHeaders(ctx context.Context, options sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
	p.headers = headers
	return p.Create(ctx, options)
}

func (p *headerFixtureProvider) UpdateHeaders(_ context.Context, _ sandbox.SandboxRef, headers map[string]map[string]string) error {
	if p.beforeUpdate != nil {
		p.beforeUpdate()
	}
	p.headers = headers
	p.updates++
	return nil
}

func TestExternalCredentialReplacement(t *testing.T) {
	p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{}}
	client := reusableClient(t, p, 0)
	value := "first"
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, Outbound: []EndpointCredential{{URL: "https://caller.example/callback", Delivery: External, Source: tokenSource(func(context.Context) (Token, error) {
		return Token{Value: value, ExpiresAt: time.Now().Add(time.Hour)}, nil
	})}}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: EndpointCredential{Delivery: Internal, Source: tokenSource(func(context.Context) (Token, error) {
		require.True(t, p.ready.Load(), "harness credentials must be resolved after readiness")
		return Token{Value: "internal", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})}}}}
	result, err := client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, "Bearer first", p.headers["caller.example"]["Authorization"])
	req.Session = &result.Session
	value = "second"
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, "Bearer second", p.headers["caller.example"]["Authorization"])
	req.Outbound = nil
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, 1, p.updates)
	require.NotEmpty(t, p.headers)
	req.Outbound = []EndpointCredential{}
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, 2, p.updates)
	require.NotNil(t, p.headers)
	require.Empty(t, p.headers)

	immutable := reusableClient(t, &fixtureProvider{}, 0)
	_, err = immutable.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
}

func TestValidateCredentialConfiguration(t *testing.T) {
	for _, auth := range []EndpointCredential{
		{Delivery: Internal},
		{Delivery: External},
		{URL: "https://other.example", Delivery: Internal, Source: tokenSource(func(context.Context) (Token, error) {
			t.Fatal("mismatched endpoint must not be resolved")
			return Token{}, nil
		})},
	} {
		p := &fixtureProvider{}
		req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: auth}}}
		_, err := reusableClient(t, p, 0).Run(t.Context(), req, nil)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		require.Zero(t, p.created.Load())
		require.Zero(t, p.prompts.Load())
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

func TestCancelDuringSandboxRecovery(t *testing.T) {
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

func TestProvisionedCredentialRefreshAfterReadiness(t *testing.T) {
	var readyAt time.Time
	p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{status: func(ctx context.Context) (sandbox.Status, error) {
		timer := time.NewTimer(time.Until(readyAt))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return sandbox.Status{}, ctx.Err()
		case <-timer.C:
			return sandbox.Status{State: sandbox.Running}, nil
		}
	}}}
	client := reusableClient(t, p, 0)
	source := tokenSource(func(context.Context) (Token, error) {
		if !p.ready.Load() {
			expires := time.Now().Add(100 * time.Millisecond)
			readyAt = expires.Add(time.Millisecond)
			return Token{Value: "provisioning-token", ExpiresAt: expires}, nil
		}
		return Token{Value: "replacement-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	_, err := client.Run(t.Context(), Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, Outbound: []EndpointCredential{{URL: "https://caller.example", Delivery: External, Source: source}}}, nil)
	require.NoError(t, err)
	require.Equal(t, 1, p.updates)
	require.Equal(t, "Bearer replacement-token", p.headers["caller.example"]["Authorization"])
}

func TestExternalCredentialRequiresSourceOnExistingSandbox(t *testing.T) {
	ref := SessionRef{Sandbox: fixtureRef, SessionID: "native"}
	const endpoint = "https://caller.example"
	for _, request := range []Request{
		{Model: ModelConfig{Name: "model", BaseURL: endpoint, Auth: EndpointCredential{Delivery: External}}},
		{MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: endpoint}}, Auth: EndpointCredential{Delivery: External}}}},
		{Outbound: []EndpointCredential{{URL: endpoint, Delivery: External}}},
	} {
		for _, resumed := range []bool{false, true} {
			p := &fixtureProvider{}
			client, err := New(p, Config{Cwd: "/workspace", Launch: Launch{Start: func(context.Context, sandbox.Provider, sandbox.SandboxRef, ModelConfig, Token) (sandbox.Command, error) {
				return sandbox.Command{Argv: []string{"fixture"}}, nil
			}}})
			require.NoError(t, err)
			req := request
			req.Input = []acp.ContentBlock{acp.TextBlock("prompt")}
			if resumed {
				req.Session = &ref
			} else {
				req.Sandbox = &ref.Sandbox
			}
			_, err = client.Run(t.Context(), req, nil)
			require.ErrorIs(t, err, sandbox.ErrInvalid)
			require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
			require.Zero(t, p.prompts.Load())
		}
	}
}
