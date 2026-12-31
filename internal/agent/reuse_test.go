package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reusableClient(t *testing.T, provider Provider, timeout time.Duration) *Client {
	t.Helper()
	launch := EinoLaunch(sandbox.Command{Argv: []string{"fixture"}})
	launch.Eino = false // The fixture also serves generic ACP agents.
	client, err := New(provider, Config{Cwd: "/workspace", Launch: launch, ProcessIdleTimeout: timeout})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}

func idleSession(t *testing.T, c *Client, ref SessionRef) *idleEntry {
	t.Helper()
	c.mu.Lock()
	session := c.idle[ref]
	c.mu.Unlock()
	return session
}

func TestReuseCredentialRotation(t *testing.T) {
	p := &fixtureProvider{serverMCP: make(chan json.RawMessage, 4), requestHook: func(params json.RawMessage, _ sandbox.Command) error {
		if strings.Contains(string(params), "Bearer revoked") {
			return errors.New("endpoint rejected")
		}
		return nil
	}}
	var launches []string
	client, err := New(p, Config{Cwd: "/workspace", ProcessIdleTimeout: time.Minute, Launch: Launch{Start: func(_ context.Context, _ sandbox.Provider, _ sandbox.SandboxRef, _ ModelConfig, token Token) (sandbox.Command, error) {
		launches = append(launches, token.Value)
		return sandbox.Command{Argv: []string{"fixture"}, Env: map[string]string{"MODEL_TOKEN": token.Value}}, nil
	}}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	modelToken, mcpToken := "model-one", "mcp-one"
	source := func(value *string) CredentialSource {
		return tokenSource(func(context.Context) (Token, error) {
			return Token{Value: *value, ExpiresAt: time.Now().Add(time.Hour)}, nil
		})
	}
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, Model: ModelConfig{Name: "model", BaseURL: "https://model.example", Auth: EndpointCredential{Delivery: Internal, Source: source(&modelToken)}}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: EndpointCredential{Delivery: Internal, Source: source(&mcpToken)}}}}
	result, err := client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	req.Session = &result.Session
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"model-one"}, launches)
	require.Equal(t, int32(1), p.opened.Load())
	modelToken = "model-two"
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"model-one", "model-two"}, launches)
	require.Equal(t, int32(2), p.opened.Load())
	mcpToken = "mcp-two"
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"model-one", "model-two", "model-two"}, launches)
	require.Equal(t, int32(3), p.opened.Load())
	require.Equal(t, int32(2), p.resumed.Load())
	require.Contains(t, string(<-p.serverMCP), "Bearer mcp-one")
	require.Contains(t, string(<-p.serverMCP), "Bearer mcp-one")
	require.Contains(t, string(<-p.serverMCP), "Bearer mcp-two")
	mcpToken = "revoked"
	_, err = client.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrAuth)
	require.Equal(t, int32(5), p.prompts.Load(), "authentication failure must not replay the prompt")
}

func TestIdleRetirement(t *testing.T) {
	for _, reason := range []string{"disconnect", "timeout"} {
		t.Run(reason, func(t *testing.T) {
			p := &fixtureProvider{}
			timeout := time.Minute
			if reason == "timeout" {
				timeout = 100 * time.Millisecond
			}
			client := reusableClient(t, p, timeout)
			req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}
			result, err := client.Run(t.Context(), req, nil)
			require.NoError(t, err)
			cached := idleSession(t, client, result.Session)
			require.NotNil(t, cached)
			switch reason {
			case "disconnect":
				require.NoError(t, cached.process.Close())
			}
			select {
			case <-cached.conn.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("cached process was not closed")
			}
			if reason == "disconnect" {
				require.Eventually(t, func() bool { return idleSession(t, client, result.Session) == nil }, time.Second, 5*time.Millisecond)
			}
			req.Session = &result.Session
			_, err = client.Run(t.Context(), req, nil)
			require.NoError(t, err)
			require.Equal(t, int32(2), p.initialized.Load())
			require.Equal(t, int32(1), p.resumed.Load())
		})
	}
}

func TestStaleWatcher(t *testing.T) {
	client := reusableClient(t, &fixtureProvider{}, time.Minute)
	req := Text("first")
	result, err := client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	first := idleSession(t, client, result.Session)
	require.NotNil(t, first)
	req.Session = &result.Session
	_, err = client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	next := idleSession(t, client, result.Session)
	require.NotNil(t, next)
	require.NotSame(t, first, next)
	require.Same(t, first.liveSession, next.liveSession)

	// Simulate an earlier timer waking up after the same worker was cached again.
	stale := &idleEntry{liveSession: first.liveSession, deadline: time.Now()}
	client.watchIdle(result.Session, stale)
	require.Same(t, next, idleSession(t, client, result.Session))
	require.True(t, next.healthy())
}

func TestFailedTurnEviction(t *testing.T) {
	p := &fixtureProvider{disconnect: true}
	client := reusableClient(t, p, time.Minute)
	result, err := client.Run(t.Context(), Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}, nil)
	require.ErrorIs(t, err, sandbox.ErrUnknown)
	require.Nil(t, idleSession(t, client, result.Session))
	require.Equal(t, int32(1), p.prompts.Load(), "unknown work must not be replayed")
}

func TestRetireBeforeExpiry(t *testing.T) {
	p := &fixtureProvider{}
	client := reusableClient(t, p, time.Minute)
	expires := time.Now().Add(300 * time.Millisecond)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, MCPServers: []MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "caller", Type: "http", Url: "https://caller.example/mcp"}}, Auth: EndpointCredential{Delivery: Internal, Source: tokenSource(func(context.Context) (Token, error) {
		return Token{Value: "short-lived", ExpiresAt: expires}, nil
	})}}}}
	result, err := client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	cached := idleSession(t, client, result.Session)
	require.NotNil(t, cached)
	require.False(t, cached.deadline.After(expires))
	select {
	case <-cached.conn.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("credential expiry did not retire process")
	}
	req.Session = &result.Session
	_, err = client.Run(t.Context(), req, nil)
	require.ErrorIs(t, err, sandbox.ErrAuth)
	require.Equal(t, int32(1), p.prompts.Load())
}

type gatedProcess struct {
	sandbox.Process
	entered func()
	release <-chan struct{}
}

func (p *gatedProcess) Wait() (sandbox.Result, error) {
	p.entered()
	<-p.release
	return p.Process.Wait()
}

func TestAwaitIdleShutdown(t *testing.T) {
	closing, release := make(chan struct{}), make(chan struct{})
	first := true
	p := &fixtureProvider{}
	p.wrap = func(process sandbox.Process) sandbox.Process {
		if first {
			first = false
			return &gatedProcess{Process: process, entered: func() { close(closing) }, release: release}
		}
		return process
	}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	client := reusableClient(t, p, 100*time.Millisecond)
	req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}}
	result, err := client.Run(t.Context(), req, nil)
	require.NoError(t, err)
	select {
	case <-closing:
	case <-time.After(3 * time.Second):
		t.Fatal("idle shutdown not started")
	}
	req.Session = &result.Session
	done := make(chan error, 1)
	go func() {
		_, err := client.Run(t.Context(), req, nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("new process loaded before old shutdown: %v", err)
	case <-time.After(50 * time.Millisecond):
		require.Equal(t, int32(1), p.opened.Load())
	}
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("session did not reload after shutdown")
	}
	require.Equal(t, int32(2), p.opened.Load())
}

func sharedSandboxClient(t *testing.T, provider Provider) *Client {
	t.Helper()
	client, err := New(provider, Config{Cwd: "/workspace", ProcessIdleTimeout: time.Minute, Launch: Launch{Start: func(_ context.Context, _ sandbox.Provider, _ sandbox.SandboxRef, model ModelConfig, _ Token) (sandbox.Command, error) {
		return sandbox.Command{Argv: []string{"fixture"}, Env: map[string]string{"FIXTURE_SESSION_ID": model.Name}}, nil
	}}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return client
}

func sharedRequest(name string, ref *sandbox.SandboxRef) Request {
	return Request{Sandbox: ref, Model: ModelConfig{Name: name}, Input: []acp.ContentBlock{acp.TextBlock("prompt")}}
}

func externalHeaders(value string) []EndpointCredential {
	return []EndpointCredential{{URL: "https://caller.example", Delivery: External, Source: tokenSource(func(context.Context) (Token, error) {
		return Token{Value: value, ExpiresAt: time.Now().Add(time.Hour)}, nil
	})}}
}

func TestSharedSandboxRotation(t *testing.T) {
	p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{}}
	client := sharedSandboxClient(t, p)
	first := sharedRequest("first", nil)
	first.Outbound = externalHeaders("original-token")
	result, err := client.Run(t.Context(), first, nil)
	require.NoError(t, err)
	first.Session = &result.Session
	_, err = client.Run(t.Context(), first, nil)
	require.NoError(t, err)
	require.Equal(t, int32(1), p.opened.Load(), "unchanged external credentials must retain the warm process")
	second, err := client.Run(t.Context(), sharedRequest("other", &result.Session.Sandbox), nil)
	require.NoError(t, err)
	oldFirst := idleSession(t, client, result.Session)
	oldSecond := idleSession(t, client, second.Session)
	require.NotNil(t, oldFirst)
	require.NotNil(t, oldSecond)
	p.beforeUpdate = func() {
		for _, old := range []*idleEntry{oldFirst, oldSecond} {
			select {
			case <-old.conn.Done():
			case <-time.After(time.Second):
				t.Fatal("incompatible process still connected during header rotation")
			}
			// Both process closes must already have completed.
			require.False(t, old.healthy())
		}
	}
	first.Session = &result.Session
	first.Outbound = externalHeaders("replacement-token")
	_, err = client.Run(t.Context(), first, nil)
	require.NoError(t, err)
	require.Equal(t, 2, p.updates)
	require.Equal(t, int32(3), p.opened.Load())
	require.Nil(t, idleSession(t, client, second.Session))
}

func TestActiveRotationConflict(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{requestHook: func(_ json.RawMessage, cmd sandbox.Command) error {
		if cmd.Env["FIXTURE_SESSION_ID"] == "other" {
			close(entered)
			<-release
		}
		return nil
	}}}
	client := sharedSandboxClient(t, p)
	first := sharedRequest("first", nil)
	result, err := client.Run(t.Context(), first, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := client.Run(ctx, sharedRequest("other", &result.Session.Sandbox), nil); done <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("other turn did not start")
	}
	first.Session = &result.Session
	first.Outbound = externalHeaders("replacement-token")
	_, err = client.Run(t.Context(), first, nil)
	require.ErrorIs(t, err, sandbox.ErrConflict)
	require.Zero(t, p.updates)
	close(release)
	require.NoError(t, <-done)
}

func TestConcurrentClose(t *testing.T) {
	closing, release := make(chan struct{}, 2), make(chan struct{})
	p := &fixtureProvider{}
	p.wrap = func(process sandbox.Process) sandbox.Process {
		return &gatedProcess{Process: process, entered: func() { closing <- struct{}{} }, release: release}
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	client := sharedSandboxClient(t, p)
	first, err := client.Run(t.Context(), sharedRequest("one", nil), nil)
	require.NoError(t, err)
	_, err = client.Run(t.Context(), sharedRequest("two", &first.Session.Sandbox), nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- client.Close() }()
	for range 2 {
		select {
		case <-closing:
		case <-time.After(time.Second):
			t.Fatal("independent process shutdowns did not overlap")
		}
	}
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("client did not close")
	}
}

type retirementProbeProcess struct {
	sandbox.Process
	wait func() (sandbox.Result, error)
}

func (p *retirementProbeProcess) Wait() (sandbox.Result, error) {
	_, _ = p.Process.Wait()
	return p.wait()
}

func TestRotationExitConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		result                              sandbox.Result
		waitErr                             error
		disconnect, evict, timeout, noReuse bool
	}{
		{name: "confirmed nonzero exit", result: sandbox.Result{ExitCode: new(7)}},
		{name: "unknown exit", waitErr: sandbox.ErrUnknown},
		{name: "exit code with wait error", result: sandbox.Result{ExitCode: new(0)}, waitErr: sandbox.ErrUnknown},
		{name: "missing exit code"},
		{name: "disconnected", waitErr: sandbox.ErrUnknown, disconnect: true},
		{name: "already evicted", waitErr: sandbox.ErrUnknown, evict: true},
		{name: "zero timeout best effort", waitErr: sandbox.ErrUnknown, noReuse: true},
		{name: "timed out then confirmed", result: sandbox.Result{ExitCode: new(0)}, timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{}}
			var observed atomic.Bool
			var release chan struct{}
			p.wrap = func(process sandbox.Process) sandbox.Process {
				if p.opened.Load() != 1 {
					return process
				}
				return &retirementProbeProcess{Process: process, wait: func() (sandbox.Result, error) {
					if release != nil {
						<-release
					}
					observed.Store(true)
					return tc.result, tc.waitErr
				}}
			}
			if tc.timeout {
				release = make(chan struct{})
				defer func() {
					select {
					case <-release:
					default:
						close(release)
					}
				}()
			}
			idleTimeout := time.Minute
			if tc.noReuse {
				idleTimeout = 0
			}
			client := reusableClient(t, p, idleTimeout)
			req := Request{Input: []acp.ContentBlock{acp.TextBlock("prompt")}, Outbound: externalHeaders("original-token")}
			first, err := client.Run(t.Context(), req, nil)
			require.NoError(t, err)
			cached := idleSession(t, client, first.Session)
			if tc.noReuse {
				require.Nil(t, cached)
			} else {
				require.NotNil(t, cached)
			}
			if tc.disconnect {
				require.NoError(t, cached.process.Close())
				require.Eventually(t, func() bool { return idleSession(t, client, first.Session) == nil }, time.Second, 5*time.Millisecond)
			} else if tc.evict {
				client.takeSession(first.Session, nil)
				require.Nil(t, idleSession(t, client, first.Session))
			}
			p.beforeUpdate = func() { require.True(t, observed.Load(), "header update preceded provider exit observation") }
			req.Session = &first.Session
			req.Outbound = externalHeaders("replacement-token")
			_, err = client.Run(t.Context(), req, nil)
			if tc.result.ExitCode != nil && tc.waitErr == nil && !tc.timeout {
				require.NoError(t, err)
				require.Equal(t, 1, p.updates)
				require.Equal(t, int32(2), p.prompts.Load())
				return
			}
			assertBlocked := func(err error) {
				t.Helper()
				require.ErrorIs(t, err, sandbox.ErrState)
				require.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
				require.Zero(t, p.updates)
				require.Equal(t, int32(1), p.prompts.Load())
				require.Equal(t, int32(1), p.opened.Load())
			}
			assertBlocked(err)
			_, err = client.Run(t.Context(), req, nil)
			assertBlocked(err)
			withoutReplacement := req
			withoutReplacement.Outbound = nil
			_, err = client.Run(t.Context(), withoutReplacement, nil)
			assertBlocked(err)
			if tc.timeout {
				// The still-running Wait can later deliver actual provider evidence.
				// Only that evidence may clear the outstanding retirement.
				close(release)
				require.Eventually(t, func() bool { return client.checkRetirements(first.Session.Sandbox) == nil }, time.Second, 5*time.Millisecond)
				_, err := client.Run(t.Context(), req, nil)
				require.NoError(t, err)
				require.Equal(t, 1, p.updates)
				require.Equal(t, int32(2), p.prompts.Load())
			}
		})
	}
}

func TestReuseIdentity(t *testing.T) {
	p := &immutableFixture{fixtureProvider: new(fixtureProvider)}
	c := reusableClient(t, p, time.Minute)
	req := Text("hi")
	req.Model.Auth.Delivery = External
	key, err := c.sessionKey(req, resolvedCredentials{})
	require.NoError(t, err)
	c.config.Launch.Eino = true
	eino, err := c.sessionKey(req, resolvedCredentials{})
	require.NoError(t, err)
	assert.NotEqual(t, key, eino)
	assert.Equal(t, p.opened.Load(), int32(0))

	req = Text("hi")
	http := &acp.McpServerHttpInline{Name: "web", Url: "https://gateway", Meta: acp.Meta{"bad": json.RawMessage("{")}}
	req.MCPServers = []MCPServer{{Server: acp.McpServer{Http: http}}}
	_, err = c.Run(t.Context(), req, nil)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.Zero(t, p.opened.Load())
}

func TestStaleSession(t *testing.T) {
	for _, reason := range []string{"expired", "offline"} {
		t.Run(reason, func(t *testing.T) {
			c := reusableClient(t, new(fixtureProvider), time.Hour)
			result, err := c.Run(t.Context(), Text("hi"), nil)
			require.NoError(t, err)
			ref := result.Session
			entry := idleSession(t, c, ref)
			require.NotNil(t, entry)
			s := c.takeSession(ref, &entry.key)
			require.NotNil(t, s)
			assert.False(t, c.keepSession(ref, s, resolvedCredentials{expiresAt: time.Now().Add(-time.Second)}))
			deadline := time.Now()
			if reason == "offline" {
				require.NoError(t, s.process.Close())
				<-s.conn.Done()
				deadline = entry.deadline
				assert.False(t, c.keepSession(ref, s, resolvedCredentials{}))
				_, err = s.run(t.Context(), acp.PromptRequest{}, result, resolvedCredentials{}, activePeer(t))
				assert.ErrorIs(t, err, sandbox.ErrTemporary)
			}

			// Model a turn arriving before the idle watcher has seen expiry or EOF.
			c.mu.Lock()
			c.idle[ref] = &idleEntry{liveSession: s, deadline: deadline, detached: make(chan struct{})}
			c.mu.Unlock()
			assert.Nil(t, c.takeSession(ref, &s.key))
			assert.Nil(t, idleSession(t, c, ref))
		})
	}
}

func TestClosedCache(t *testing.T) {
	c := reusableClient(t, new(fixtureProvider), time.Minute)
	result, err := c.Run(t.Context(), Text("hi"), nil)
	require.NoError(t, err)
	ref := result.Session
	entry := idleSession(t, c, ref)
	require.NotNil(t, entry)
	s := c.takeSession(ref, &entry.key)
	require.NotNil(t, s)
	defer s.close(true)
	require.NoError(t, c.Close())
	assert.False(t, c.keepSession(ref, s, resolvedCredentials{}))
	assert.ErrorIs(t, c.prepareHeaderUpdate(&activeRun{}, fixtureRef, [32]byte{}), sandbox.ErrState)
}

func TestSandboxIsolation(t *testing.T) {
	p := &headerFixtureProvider{fixtureProvider: new(fixtureProvider)}
	c := sharedSandboxClient(t, p)
	other := fixtureRef
	other.ID = "unrelated"
	result, err := c.Run(t.Context(), sharedRequest("kept", &other), nil)
	require.NoError(t, err)
	original := idleSession(t, c, result.Session)
	require.NotNil(t, original)

	active := &activeRun{done: make(chan struct{})}
	require.NoError(t, c.reserve(active, SessionRef{Sandbox: other, SessionID: "busy"}))
	defer c.release(active, "", nil)
	req := sharedRequest("fresh", &fixtureRef)
	req.Outbound = externalHeaders("replacement")
	_, err = c.Run(t.Context(), req, nil)
	require.NoError(t, err)
	assert.Same(t, original, idleSession(t, c, result.Session))
	require.NoError(t, c.DeleteSandbox(t.Context(), fixtureRef))
	assert.Same(t, original, idleSession(t, c, result.Session))
	assert.True(t, original.healthy())
	c.mu.Lock()
	_, tracked := c.processes[original.retirement]
	c.mu.Unlock()
	assert.True(t, tracked)
}

type failedClose struct{ sandbox.Process }

func (p failedClose) Close() error {
	return errors.Join(p.Process.Close(), sandbox.ErrUnknown)
}

func TestRotationCloseError(t *testing.T) {
	p := &headerFixtureProvider{fixtureProvider: &fixtureProvider{wrap: func(process sandbox.Process) sandbox.Process {
		return failedClose{process}
	}}}
	c := reusableClient(t, p, time.Hour)
	result, err := c.Run(t.Context(), Text("hi"), nil)
	require.NoError(t, err)
	req := Text("again")
	req.Session = &result.Session
	req.Outbound = externalHeaders("replacement")
	_, err = c.Run(t.Context(), req, nil)
	assert.ErrorIs(t, err, sandbox.ErrTemporary)
	assert.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
	assert.Zero(t, p.updates)
}
