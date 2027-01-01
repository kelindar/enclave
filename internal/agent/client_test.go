package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	nativeSession = "native"
	testWorker    = "worker"
	lookupTool    = "lookup"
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
	messages                              []Message
	sendMessages                          bool
	responses                             map[string]fixtureReply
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

type fixtureReply struct {
	Result any               `json:"result,omitempty"`
	Error  *acp.RequestError `json:"error,omitempty"`
}

type fixtureRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type fixtureWorker struct {
	*fixtureProvider
	encoder                *json.Encoder
	cmd                    sandbox.Command
	id                     string
	pending, sessionParams json.RawMessage
}

func (p *fixtureProvider) serve(conn net.Conn, cmd sandbox.Command) {
	defer conn.Close()
	worker := fixtureWorker{fixtureProvider: p, encoder: json.NewEncoder(conn), cmd: cmd, id: cmp.Or(cmd.Env["FIXTURE_SESSION_ID"], nativeSession)}
	decoder := json.NewDecoder(conn)
	for {
		var req fixtureRequest
		if decoder.Decode(&req) != nil || !worker.handle(req) {
			return
		}
	}
}

func (w *fixtureWorker) handle(req fixtureRequest) bool {
	if reply, ok := w.responses[req.Method]; ok {
		// Stay connected after an RPC error, since EOF can race its delivery.
		return w.respond(req.ID, reply)
	}
	switch req.Method {
	case "initialize":
		w.initialized.Add(1)
		return w.respond(req.ID, fixtureReply{Result: w.capabilities()})
	case "session/new", "session/resume", "session/load":
		return w.open(req)
	case "session/prompt":
		w.prompts.Add(1)
		if w.eino {
			return w.einoPrompt(req)
		}
		return w.genericPrompt(req)
	case "session/cancel":
		if w.pending == nil {
			return true
		}
		id := w.pending
		w.pending = nil
		messages := []Message{textMessage("user", "cancelled"), {Role: "assistant", ToolCalls: []einowire.ToolCall{{ID: "unfinished", Name: lookupTool}}}}
		return w.complete(id, acp.StopReasonCancelled, messages)
	default:
		return false
	}
}

func (w *fixtureWorker) open(req fixtureRequest) bool {
	w.sessionParams = req.Params
	if w.serverMCP != nil {
		w.serverMCP <- req.Params
	}
	if req.Method == "session/new" {
		return w.respond(req.ID, fixtureReply{Result: acp.NewSessionResponse{SessionId: acp.SessionId(w.id)}})
	}
	w.resumed.Add(1)
	if req.Method == "session/load" && !w.notify("historical") {
		return false
	}
	return w.respond(req.ID, fixtureReply{Result: struct{}{}})
}

func (w *fixtureWorker) capabilities() map[string]any {
	caps := map[string]any{"mcpCapabilities": acp.McpCapabilities{Http: true}, "loadSession": w.load}
	if !w.load || w.eino {
		caps["sessionCapabilities"] = map[string]any{"resume": struct{}{}}
	}
	response := map[string]any{"protocolVersion": 1, "agentCapabilities": caps}
	if w.eino {
		var worker any = w.workerCaps
		if w.workerCaps == nil {
			worker = einowire.Capabilities{Major: 1, TurnID: true, ToolEvents: true}
		}
		response["_meta"] = map[string]any{einowire.Key: true, einowire.WorkerKey: worker}
	}
	return response
}

func (w *fixtureWorker) genericPrompt(req fixtureRequest) bool {
	if w.requestHook != nil && w.requestHook(w.sessionParams, w.cmd) != nil {
		return w.respond(req.ID, fixtureReply{Error: acp.NewAuthRequired(nil)})
	}
	if w.dispatched != nil {
		close(w.dispatched)
	}
	switch {
	case !w.notify("hello") || w.disconnect:
		return false
	case w.block:
		w.pending = req.ID
		return true
	default:
		return w.notify(" world") && w.complete(req.ID, acp.StopReasonEndTurn, nil)
	}
}

func (w *fixtureWorker) einoPrompt(req fixtureRequest) bool {
	select {
	case w.prompt <- req.Params:
	default:
	}
	if w.id == w.blockSession {
		w.pending = req.ID
		close(w.dispatched)
		return true
	}
	messages := w.messages
	if messages == nil {
		messages = []Message{textMessage("user", "current"), textMessage("assistant", "ok")}
	}
	return w.notify("ok") && w.complete(req.ID, acp.StopReasonEndTurn, messages)
}

func (w *fixtureWorker) complete(id json.RawMessage, reason acp.StopReason, messages []Message) bool {
	result := map[string]any{"stopReason": reason}
	if w.eino && w.sendMessages {
		result["_meta"] = map[string]any{einowire.Key: einowire.Result[Message]{Messages: messages}}
	}
	return w.respond(id, fixtureReply{Result: result})
}

func (w *fixtureWorker) respond(id json.RawMessage, reply fixtureReply) bool {
	return w.encoder.Encode(struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		fixtureReply
	}{"2.0", id, reply}) == nil
}

func (w *fixtureWorker) notify(text string) bool {
	event := acp.SessionNotification{SessionId: acp.SessionId(w.id), Update: acp.UpdateAgentMessageText(text)}
	return w.encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": event}) == nil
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

func TestRequestValidation(t *testing.T) {
	_, err := New(nil, Config{Cwd: "/tmp", Launch: EinoLaunch(sandbox.Command{Argv: []string{testWorker}})})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	p := new(fixtureProvider)
	c := reusableClient(t, p, 0)
	for name, req := range map[string]Request{
		"empty":              {},
		"malformed input":    {Input: []acp.ContentBlock{{}}},
		"missing session ID": {Session: &SessionRef{Sandbox: fixtureRef}},
		"missing sandbox ID": {Session: &SessionRef{SessionID: nativeSession}},
		"empty sandbox":      {Sandbox: &sandbox.SandboxRef{}},
	} {
		t.Run(name, func(t *testing.T) {
			if req.Session != nil || req.Sandbox != nil {
				req.Input = Text("hi").Input
			}
			_, err := c.Run(t.Context(), req, nil)
			assert.ErrorIs(t, err, sandbox.ErrInvalid)
		})
	}
	assert.Zero(t, p.created.Load())
	assert.Zero(t, p.opened.Load())
}

func TestCloseAdmission(t *testing.T) {
	p := new(fixtureProvider)
	c := reusableClient(t, p, 0)
	c.config.Provision = func(context.Context, sandbox.CreateOptions, map[string]map[string]string) (sandbox.SandboxRef, error) {
		return fixtureRef, c.Close()
	}
	result, err := c.Run(t.Context(), Text("hi"), nil)
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.Equal(t, fixtureRef, result.Session.Sandbox)
	_, err = c.Run(t.Context(), Text("again"), nil)
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
	assert.Zero(t, p.opened.Load())
	assert.Equal(t, int32(1), p.deleted.Load())
}

func TestProvisionFailure(t *testing.T) {
	for name, cause := range map[string]error{
		"deadline": context.DeadlineExceeded,
		"cancel":   context.Canceled,
		"provider": sandbox.ErrTemporary,
	} {
		t.Run(name, func(t *testing.T) {
			c := reusableClient(t, new(fixtureProvider), 0)
			c.config.Provision = func(context.Context, sandbox.CreateOptions, map[string]map[string]string) (sandbox.SandboxRef, error) {
				return fixtureRef, cause
			}
			result, err := c.Run(t.Context(), Text("hi"), nil)
			assert.ErrorIs(t, err, cause)
			assert.Equal(t, fixtureRef, result.Session.Sandbox)
			if !errors.Is(cause, sandbox.ErrTemporary) {
				assert.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
			}
		})
	}
	c := reusableClient(t, new(fixtureProvider), 0)
	req := Text("hi")
	req.Outbound = externalHeaders("token")
	_, err := c.Run(t.Context(), req, nil)
	assert.ErrorIs(t, err, sandbox.ErrUnsupported)
}

type resumingProvider struct {
	*fixtureProvider
	count int
}

func (p *resumingProvider) ResumeSandbox(context.Context, sandbox.SandboxRef) error {
	p.count++
	return nil
}

func TestSandboxRecovery(t *testing.T) {
	for name, tc := range map[string]struct {
		state        sandbox.State
		wake, resume bool
		want         error
	}{
		"failed":                           {state: sandbox.Failed, want: sandbox.ErrState},
		"new session wakes explicitly":     {state: sandbox.Paused, wake: true},
		"resumed session wakes explicitly": {state: sandbox.Paused, wake: true, resume: true},
		"implicit wake":                    {state: sandbox.Paused},
	} {
		t.Run(name, func(t *testing.T) {
			p := &fixtureProvider{status: func(context.Context) (sandbox.Status, error) { return sandbox.Status{State: tc.state}, nil }}
			waker := &resumingProvider{fixtureProvider: p}
			var provider Provider = p
			if tc.wake {
				provider = waker
			}
			c := reusableClient(t, provider, 0)
			req := Text("hi")
			if tc.resume {
				req.Session = &SessionRef{Sandbox: fixtureRef, SessionID: nativeSession}
			}
			_, err := c.Run(t.Context(), req, nil)
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.wake, waker.count == 1)
		})
	}
}

func TestPendingSandbox(t *testing.T) {
	for name, ready := range map[string]bool{"ready": true, "deadline exceeded": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checks := 0
				p := &fixtureProvider{status: func(context.Context) (sandbox.Status, error) {
					checks++
					if checks == 2 && ready {
						return sandbox.Status{State: sandbox.Running}, nil
					}
					return sandbox.Status{State: sandbox.Pending}, nil
				}}
				c := reusableClient(t, p, 0)
				running, err := c.recoverSandbox(t.Context(), fixtureRef)
				assert.Equal(t, ready, running)
				if ready {
					assert.NoError(t, err)
					assert.Equal(t, 2, checks)
				} else {
					assert.ErrorIs(t, err, context.DeadlineExceeded)
				}
			})
		})
	}
}

func TestCancellationTarget(t *testing.T) {
	c := reusableClient(t, new(fixtureProvider), 0)
	ref := SessionRef{Sandbox: fixtureRef}
	first := &activeRun{cancel: func() { t.Fatal("cancelled a pending session") }, done: make(chan struct{})}
	next := &activeRun{done: make(chan struct{})}
	require.NoError(t, c.reserve(first, ref))
	require.NoError(t, c.reserve(next, ref))
	assert.ErrorIs(t, c.CancelAndWait(t.Context(), ref), sandbox.ErrUnsupported)
	c.release(first, "", nil)
	ref.SessionID = nativeSession
	require.NoError(t, c.reserve(next, ref))
	assert.ErrorIs(t, c.CancelAndWait(t.Context(), SessionRef{Sandbox: fixtureRef, SessionID: "other"}), sandbox.ErrUnsupported)
	other := ref
	other.Sandbox.ID = "different"
	assert.ErrorIs(t, c.CancelAndWait(t.Context(), other), sandbox.ErrUnsupported)
	next.cancel = func() { c.release(next, acp.StopReasonEndTurn, nil) }
	err := c.CancelAndWait(t.Context(), ref)
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.Equal(t, sandbox.Confirmed, failureOutcome(t, err))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	unconfirmed := &activeRun{cancel: cancel, done: make(chan struct{})}
	require.NoError(t, c.reserve(unconfirmed, ref))
	err = c.CancelAndWait(ctx, ref)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, sandbox.Unknown, failureOutcome(t, err))
	c.release(unconfirmed, "", err)
}

func TestFailureKinds(t *testing.T) {
	for name, tc := range map[string]struct{ cause, want error }{
		"classified":   {&sandbox.Error{Kind: sandbox.ErrNotFound}, sandbox.ErrNotFound},
		"nested":       {&sandbox.Error{Cause: sandbox.ErrState}, sandbox.ErrState},
		"unclassified": {errors.New("private"), sandbox.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			err := launchError(tc.cause)
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
		})
	}
	err := protocolError("prompt", sandbox.Unknown, errors.New("private"))
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.NotContains(t, err.Error(), "private")
}

func TestObserverFailure(t *testing.T) {
	for _, kind := range []EventType{SessionUpdate, TurnCompleted} {
		t.Run(string(kind), func(t *testing.T) {
			client := reusableClient(t, new(fixtureProvider), time.Minute)
			result, err := client.Run(t.Context(), Text("hi"), func(e Event) error {
				if e.Type == kind {
					return sandbox.ErrConflict
				}
				return nil
			})
			assert.ErrorIs(t, err, sandbox.ErrConflict)
			assert.Nil(t, idleSession(t, client, result.Session))
		})
	}
	p := new(peer)
	usage := &acp.Usage{Meta: acp.Meta{"malformed": json.RawMessage("{")}}
	_, err := p.complete(Result{}, acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: usage}, nil, false)
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.Equal(t, sandbox.Confirmed, failureOutcome(t, err))
}
