package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/require"
)

type immutableFixture struct {
	*fixtureProvider
	headers map[string]map[string]string
}

func (p *immutableFixture) CreateWithHeaders(ctx context.Context, opts sandbox.CreateOptions, h map[string]map[string]string) (sandbox.SandboxRef, error) {
	p.headers = h
	return p.Create(ctx, opts)
}

func TestImmutableContinuation(t *testing.T) {
	p := &immutableFixture{fixtureProvider: newEinoFixtureProvider(true)}
	p.serverMCP = make(chan json.RawMessage, 1)
	launch := EinoLaunch(sandbox.Command{Argv: []string{"fixture"}})
	start := launch.Start
	launch.Start = func(ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef, m ModelConfig, token Token) (sandbox.Command, error) {
		cmd, err := start(ctx, provider, ref, m, token)
		require.Empty(t, token.Value)
		require.NotContains(t, cmd.Env, "ENCLAVE_MODEL_TOKEN")
		return cmd, err
	}
	c, err := New(p, Config{Launch: launch, Cwd: "/workspace", ProcessIdleTimeout: time.Hour, MinimumTokenValidity: time.Minute})
	require.NoError(t, err)
	defer c.Close()
	expiry := time.Now().Add(10 * time.Minute)
	auth := EndpointCredential{Delivery: External, Source: tokenSource(func(context.Context) (Token, error) { return Token{Value: "external-only", ExpiresAt: expiry}, nil })}
	req := Request{TurnID: "first", Input: []acp.ContentBlock{acp.TextBlock("current")}, Model: ModelConfig{Name: "fixture", BaseURL: "https://caller.example/v1", Auth: auth}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: auth}}}
	req.MCPServers[0].Auth.Header = "aUTHORIZATION"
	req.MCPServers[0].Auth.Source = externalHeaders("different")[0].Source
	_, err = c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrConflict)
	require.Zero(t, p.created.Load())
	req.MCPServers[0].Auth = auth
	first, err := c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]string{"caller.example": {"Authorization": "Bearer external-only"}}, p.headers)
	for _, data := range []json.RawMessage{<-p.serverMCP, <-p.prompt} {
		require.NotContains(t, string(data), "external-only")
		require.Contains(t, string(data), "first")
	}
	req.Session = &first.Session
	req.Model.Auth = EndpointCredential{}
	req.MCPServers[0].Auth = EndpointCredential{}
	req.TurnID = "second"
	second, err := c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, first.Session, second.Session)
	require.Equal(t, int32(1), p.opened.Load())
	warm := idleSession(t, c, first.Session)
	require.NotNil(t, warm)
	require.Equal(t, expiry.Add(-time.Minute), warm.idleUntil)
	req.Outbound = externalHeaders("replacement")
	got, err := c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, ErrRecreationRequired)
	require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	require.Equal(t, first.Session, got.Session)
	require.Equal(t, int32(2), p.prompts.Load())
}

func TestEditedContinuation(t *testing.T) {
	p := newEinoFixtureProvider(true)
	c := reusableClient(t, p, time.Minute)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("current")}}
	initial, err := c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	<-p.prompt
	req.Session = &initial.Session
	url := "https://example.org/image"
	for _, id := range []string{"warm", "cold", "recreated"} {
		switch id {
		case "cold":
			require.NoError(t, c.Close())
			c = reusableClient(t, p, time.Minute)
		case "recreated":
			require.NoError(t, c.DeleteSandbox(t.Context(), initial.Session.Sandbox))
			p = newEinoFixtureProvider(true)
			c = sharedSandboxClient(t, p)
			c.config.Provision = func(context.Context, sandbox.CreateOptions, map[string]map[string]string) (sandbox.SandboxRef, error) {
				return sandbox.SandboxRef{Provider: "fixture", ID: "replacement"}, nil
			}
			req.Model.Name = "fresh"
			req.Session = nil
		}
		req.TurnID = id
		req.History = []*schema.Message{
			{Role: schema.User, UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: id}, {Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{URL: &url}}}}},
			schema.AssistantMessage("", []schema.ToolCall{{ID: "call-" + id, Type: "function", Function: schema.FunctionCall{Name: "lookup", Arguments: "{}"}}}),
			{Role: schema.Tool, ToolCallID: "call-" + id, Content: "edited-" + id}, schema.AssistantMessage("approved-"+id, nil)}
		var ids []string
		got, err := c.Run(t.Context(), req, func(e Event) error { ids = append(ids, e.TurnID); return nil })
		require.NoError(t, err)
		require.Equal(t, id, got.TurnID)
		require.Equal(t, []string{id, id, id}, ids)
		require.Equal(t, req.History, einoPrompt(t, <-p.prompt).History)
		if id == "recreated" {
			require.Equal(t, "replacement", got.Session.Sandbox.ID)
			require.Equal(t, "fresh", got.Session.SessionID)
		} else {
			require.Equal(t, initial.Session, got.Session)
		}
		if id == "cold" {
			require.Equal(t, int32(1), p.resumed.Load())
		} else {
			require.Equal(t, int32(1), p.opened.Load())
			require.Zero(t, p.resumed.Load())
		}
	}
}

func TestSessionReadyCannotRedirectPrompt(t *testing.T) {
	p := newEinoFixtureProvider(true)
	c := reusableClient(t, p, time.Minute)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("current")}}
	for range 2 {
		var updates int
		result, err := c.Run(t.Context(), req, func(e Event) error {
			if e.Type == SessionReady {
				e.Session.SessionID = "changed"
			}
			if e.Type == SessionUpdate {
				updates++
			}
			return nil
		})
		require.NoError(t, err)
		var sent acp.PromptRequest
		require.NoError(t, json.Unmarshal(<-p.prompt, &sent))
		require.Equal(t, acp.SessionId("native"), sent.SessionId)
		require.Equal(t, "native", result.Session.SessionID)
		require.Equal(t, 1, updates)
		req.Session = &result.Session
	}
	require.Equal(t, int32(1), p.opened.Load())
}

func TestConcurrentSessions(t *testing.T) {
	p := newEinoFixtureProvider(true)
	p.blockSession = "a"
	p.dispatched = make(chan struct{})
	c := sharedSandboxClient(t, p)
	ready, release := make(chan struct{}, 1), make(chan struct{})
	type outcome struct {
		r   Result
		err error
	}
	results := make(chan outcome, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	run := func(id string) Request {
		req := sharedRequest(id, nil)
		req.TurnID = id
		req.Session = &SessionRef{Sandbox: fixtureRef, SessionID: id}
		go func() {
			r, err := c.Run(ctx, req, func(e Event) error {
				if e.TurnID != id {
					return sandbox.ErrState
				}
				if e.Type == SessionReady && id == "b" {
					ready <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return nil
			})
			results <- outcome{r, err}
		}()
		return req
	}
	first := run("a")
	run("b")
	for _, ch := range []<-chan struct{}{p.dispatched, ready} {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	first.TurnID = "duplicate"
	r, err := c.Run(ctx, first, nil)
	require.ErrorIs(t, err, sandbox.ErrConflict)
	require.Equal(t, "duplicate", r.TurnID)
	require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	require.NoError(t, c.Cancel(ctx, *first.Session))
	close(release)
	for range 2 {
		got := <-results
		if got.r.TurnID == "a" {
			require.NoError(t, got.err)
			require.Equal(t, acp.StopReasonCancelled, got.r.StopReason)
			require.Error(t, ValidateHistory(got.r.Messages))
		} else {
			require.NoError(t, got.err)
			require.True(t, got.r.Complete())
		}
	}
	require.Equal(t, int32(2), p.prompts.Load())
	<-p.prompt
	<-p.prompt
	p.blockSession = ""
	first.TurnID = "after"
	first.History = []*schema.Message{schema.UserMessage("approved")}
	_, err = c.Run(ctx, first, nil)
	require.NoError(t, err)
	require.Equal(t, first.History, einoPrompt(t, <-p.prompt).History)
}

func TestWorkerContract(t *testing.T) {
	for _, caps := range []map[string]any{{}, {"major": 2, "turn_id": true}, {"major": 1}, {"major": 1, "turn_id": true, "tool_events": true}} {
		p := newEinoFixtureProvider(true)
		p.workerCaps = caps
		p.serverMCP = make(chan json.RawMessage, 2)
		c := reusableClient(t, p, 0)
		req := Request{TurnID: "test", Input: []acp.ContentBlock{acp.TextBlock("test")}}
		_, err := c.Run(t.Context(), req, nil)
		if caps["major"] == 1 && caps["turn_id"] == true {
			require.NoError(t, err)
			continue
		}
		require.ErrorIs(t, err, sandbox.ErrUnsupported)
		require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
		require.Zero(t, p.prompts.Load())
		req.Session = &SessionRef{Sandbox: fixtureRef, SessionID: "native"}
		_, err = c.Run(t.Context(), req, nil)
		require.ErrorIs(t, err, sandbox.ErrUnsupported)
		require.Empty(t, p.serverMCP)
		require.Zero(t, p.resumed.Load())
		require.Zero(t, p.prompts.Load())
	}
	c := reusableClient(t, &fixtureProvider{}, 0)
	for _, id := range []string{"bad\nheader", "unsupported"} {
		r, err := c.Run(t.Context(), Request{TurnID: id, Input: []acp.ContentBlock{acp.TextBlock("test")}}, nil)
		require.Equal(t, id, r.TurnID)
		require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	}
}

func TestWarmWorkerContract(t *testing.T) {
	p := newEinoFixtureProvider(true)
	p.workerCaps = map[string]any{"major": 1, "turn_id": true}
	c := reusableClient(t, p, time.Minute)
	req := Request{TurnID: "first", Input: []acp.ContentBlock{acp.TextBlock("test")}}
	first, err := c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	req.Session = &first.Session
	req.TurnID = "warm"
	_, err = c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	req.Settings.LocalTools = []string{"shell"}
	_, err = c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
	require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	require.Equal(t, int32(1), p.opened.Load())
	require.Equal(t, int32(2), p.prompts.Load())
}

func TestImmutableDeadlineAtDispatch(t *testing.T) {
	p := &immutableFixture{fixtureProvider: newEinoFixtureProvider(true)}
	c := reusableClient(t, p, time.Minute)
	c.config.MinimumTokenValidity = time.Minute
	expiry := time.Now().Add(time.Second)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("current")}, Outbound: externalHeaders("placeholder")}
	req.Outbound[0].Source = tokenSource(func(context.Context) (Token, error) { return Token{Value: "temporary", ExpiresAt: expiry}, nil })
	_, err := c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrAuth)
	require.Zero(t, p.created.Load())
	expiry = time.Now().Add(time.Minute + 500*time.Millisecond)
	first, err := c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	req.Outbound = nil
	req.Session = &first.Session
	_, err = c.Run(t.Context(), req, func(e Event) error {
		if e.Type == SessionReady {
			time.Sleep(time.Until(expiry.Add(-time.Minute)) + time.Millisecond)
		}
		return nil
	})
	require.ErrorIs(t, err, ErrRecreationRequired)
	require.ErrorIs(t, err, sandbox.ErrAuth)
	require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	require.Equal(t, int32(1), p.prompts.Load())
}

func TestReservedCorrelationHeader(t *testing.T) {
	p := newEinoFixtureProvider(true)
	c := reusableClient(t, p, 0)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, Outbound: externalHeaders("test")}
	req.Outbound[0].Header = "x-enclave-turn-id"
	_, err := c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	req.Outbound = nil
	req.MCPServers = []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp", Headers: []acp.HttpHeader{{Name: einowire.TurnHeader, Value: "spoofed"}}}}}}
	_, err = c.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	require.Zero(t, p.created.Load())
}
