package agent

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProtocol(t *testing.T) {
	data, err := os.ReadFile("testdata/protocol.json")
	require.NoError(t, err)
	var cases map[string]struct {
		Responses map[string]fixtureReply
		Resume    bool
		Category  string
		Outcome   sandbox.Outcome
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &fixtureProvider{responses: tc.Responses}
			req := Text("hi")
			req.Model = ModelConfig{Name: "test", BaseURL: "https://gateway", Auth: EndpointCredential{Delivery: Internal, Source: externalHeaders("private")[0].Source}}
			if tc.Resume {
				req.Session = &SessionRef{Sandbox: fixtureRef, SessionID: nativeSession}
			}
			var failed *EventError
			result, err := reusableClient(t, p, 0).Run(t.Context(), req, func(e Event) error {
				if e.Type == TurnFailed {
					failed = e.Error
				}
				return nil
			})
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.Category, failure.Category())
			assert.Equal(t, tc.Outcome, failure.Outcome)
			require.NotNil(t, failed)
			assert.Equal(t, tc.Outcome, failed.Outcome)
			assert.NotContains(t, failed.Message, "private")
			assert.Empty(t, result.StopReason)
			assert.NotEqual(t, "private", result.Session.SessionID)
		})
	}
}

func TestHostCallbacks(t *testing.T) {
	var s liveSession
	ctx := t.Context()
	assert.NoError(t, s.CompleteElicitation(ctx, acp.CompleteElicitationNotification{}))
	check := func(_ any, err error) {
		t.Helper()
		var remote *acp.RequestError
		require.ErrorAs(t, err, &remote)
		assert.Equal(t, -32601, remote.Code)
	}
	check(s.CreateElicitation(ctx, acp.CreateElicitationRequest{}))
	check(s.ReadTextFile(ctx, acp.ReadTextFileRequest{}))
	check(s.WriteTextFile(ctx, acp.WriteTextFileRequest{}))
	check(s.CreateTerminal(ctx, acp.CreateTerminalRequest{}))
	check(s.KillTerminal(ctx, acp.KillTerminalRequest{}))
	check(s.TerminalOutput(ctx, acp.TerminalOutputRequest{}))
	check(s.ReleaseTerminal(ctx, acp.ReleaseTerminalRequest{}))
	check(s.WaitForTerminalExit(ctx, acp.WaitForTerminalExitRequest{}))
}

func TestCallbackRouting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var s liveSession
	req := acp.RequestPermissionRequest{SessionId: "active", Options: []acp.PermissionOption{{OptionId: "reject", Kind: acp.PermissionOptionKindRejectOnce}}}
	update := acp.SessionNotification{SessionId: req.SessionId, Update: acp.UpdateAgentMessageText("first")}
	require.NoError(t, s.SessionUpdate(ctx, update))
	response, err := s.RequestPermission(ctx, req)
	require.NoError(t, err)
	assert.NotNil(t, response.Outcome.Cancelled)

	turn := &peer{turnCtx: ctx, cancel: cancel, sessionID: string(req.SessionId)}
	s.current.Store(turn)
	response, err = s.RequestPermission(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, response.Outcome.Selected)
	assert.Equal(t, req.Options[0].OptionId, response.Outcome.Selected.OptionId)
	require.NoError(t, s.SessionUpdate(ctx, update))
	out, err := turn.finish()
	require.NoError(t, err)
	assert.Len(t, out, 1)
}

func TestWorkerFeatures(t *testing.T) {
	for name, server := range map[string]acp.McpServer{
		"HTTP": {Http: &acp.McpServerHttpInline{}},
		"SSE":  {Sse: &acp.McpServerSseInline{}},
		"ACP":  {Acp: &acp.McpServerAcpInline{}},
	} {
		t.Run(name, func(t *testing.T) {
			s := new(liveSession)
			servers := []acp.McpServer{server}
			assert.ErrorIs(t, s.validate(Text("hi"), servers, false), sandbox.ErrUnsupported)
			s.caps.McpCapabilities = acp.McpCapabilities{Http: true, Sse: true, Acp: true}
			assert.NoError(t, s.validate(Text("hi"), servers, false))
		})
	}
	for name, part := range map[string]acp.ContentBlock{
		"image":    {Image: &acp.ContentBlockImage{}},
		"audio":    {Audio: &acp.ContentBlockAudio{}},
		"resource": {Resource: &acp.ContentBlockResource{}},
	} {
		t.Run(name, func(t *testing.T) {
			s := new(liveSession)
			req := Request{Input: []acp.ContentBlock{part}}
			assert.ErrorIs(t, s.validate(req, nil, false), sandbox.ErrUnsupported)
			s.caps.PromptCapabilities = acp.PromptCapabilities{Image: true, Audio: true, EmbeddedContext: true}
			assert.NoError(t, s.validate(req, nil, false))
		})
	}
}

func TestLaunchPreflight(t *testing.T) {
	for name, tc := range map[string]struct {
		cmd     sandbox.Command
		expires time.Time
		want    error
	}{
		"invalid command": {want: sandbox.ErrInvalid},
		"expired token":   {cmd: sandbox.Command{Argv: []string{testWorker}}, expires: time.Now().Add(-time.Hour), want: sandbox.ErrAuth},
	} {
		t.Run(name, func(t *testing.T) {
			p := new(fixtureProvider)
			c := reusableClient(t, p, 0)
			c.config.Launch.Start = func(context.Context, sandbox.Provider, sandbox.SandboxRef, ModelConfig, Token) (sandbox.Command, error) {
				return tc.cmd, nil
			}
			creds := resolvedCredentials{expiresAt: tc.expires}
			_, err := c.openSession(t.Context(), Text("hi"), creds, &SessionRef{Sandbox: fixtureRef}, &activeRun{})
			assert.ErrorIs(t, err, tc.want)
			assert.Zero(t, p.opened.Load())
		})
	}
}

func TestRetirementScope(t *testing.T) {
	c := reusableClient(t, &headerFixtureProvider{fixtureProvider: new(fixtureProvider)}, 0)
	first := &processRetirement{ref: fixtureRef, unresolved: true}
	c.processes[first] = struct{}{}
	other := &processRetirement{ref: sandbox.SandboxRef{ID: "different"}}
	c.processes[other] = struct{}{}
	c.recordExit(other, false)
	replacement := &processRetirement{ref: fixtureRef, headers: [32]byte{1}}
	c.processes[replacement] = struct{}{}
	c.recordExit(replacement, false)
	assert.Len(t, c.processes, 3)
	assert.True(t, other.unresolved)
	assert.True(t, replacement.unresolved)
}

func TestEstablishExpiry(t *testing.T) {
	s := &liveSession{owner: reusableClient(t, new(fixtureProvider), 0)}
	creds := resolvedCredentials{expiresAt: time.Now().Add(-time.Second)}
	err := s.establish(t.Context(), Text("hi"), creds, &SessionRef{Sandbox: fixtureRef}, new(activeRun))
	assert.ErrorIs(t, err, sandbox.ErrAuth)
	assert.Equal(t, sandbox.NotDispatched, failureOutcome(t, err))
}
