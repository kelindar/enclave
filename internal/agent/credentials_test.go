package agent

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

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

func TestImmutableDispatchDeadline(t *testing.T) {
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

type tokenSource func(context.Context) (Token, error)

func (f tokenSource) Token(ctx context.Context) (Token, error) { return f(ctx) }

func TestDispatchExpiry(t *testing.T) {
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
	for name, auth := range map[string]EndpointCredential{
		"missing internal source": {Delivery: Internal},
		"missing external source": {Delivery: External},
		"mismatched endpoint": {URL: "https://other.example", Delivery: Internal, Source: tokenSource(func(context.Context) (Token, error) {
			t.Fatal("mismatched endpoint must not be resolved")
			return Token{}, nil
		})},
	} {
		t.Run(name, func(t *testing.T) {
			p := &fixtureProvider{}
			req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: auth}}}
			_, err := reusableClient(t, p, 0).Run(t.Context(), req, nil)
			require.ErrorIs(t, err, sandbox.ErrInvalid)
			require.Zero(t, p.created.Load())
			require.Zero(t, p.prompts.Load())
		})
	}
}

func TestRefreshAfterReadiness(t *testing.T) {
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

func TestMissingExternalSource(t *testing.T) {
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
