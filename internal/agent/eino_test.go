package agent

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEinoLaunch(t *testing.T) {
	command := sandbox.Command{Argv: []string{"enclave-eino"}, Env: map[string]string{"KEEP": "yes"}}
	launch := EinoLaunch(command)
	_, err := launch.Start(t.Context(), nil, sandbox.SandboxRef{}, ModelConfig{Name: "missing URL"}, Token{})
	require.ErrorIs(t, err, sandbox.ErrInvalid)

	configured, err := launch.Start(t.Context(), nil, sandbox.SandboxRef{}, ModelConfig{
		Name:    "gpt-test",
		BaseURL: "https://model.example/v1",
		Auth: EndpointCredential{
			Header:   "X-Model-Token",
			Delivery: Internal,
		},
	}, Token{Value: "model-token", ExpiresAt: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	require.Equal(t, "yes", configured.Env["KEEP"])
	require.Equal(t, "https://model.example/v1", configured.Env["ENCLAVE_MODEL_URL"])
	require.Equal(t, "gpt-test", configured.Env["ENCLAVE_MODEL_NAME"])
	require.Equal(t, "model-token", configured.Env["ENCLAVE_MODEL_TOKEN"])
	require.Equal(t, "X-Model-Token", configured.Env["ENCLAVE_MODEL_HEADER"])
	require.Equal(t, "false", configured.Env["ENCLAVE_MODEL_EXTERNAL"])

	external, err := launch.Start(t.Context(), nil, sandbox.SandboxRef{}, ModelConfig{
		Name:    "gpt-test",
		BaseURL: "https://model.example/v1",
		Auth:    EndpointCredential{Delivery: External},
	}, Token{Value: "must-not-enter-sandbox"})
	require.NoError(t, err)
	require.Empty(t, external.Env["ENCLAVE_MODEL_TOKEN"])
	require.Equal(t, "true", external.Env["ENCLAVE_MODEL_EXTERNAL"])
}

func TestEinoWarmHistory(t *testing.T) {
	provider := newEinoFixtureProvider(true)
	client := reusableClient(t, provider, time.Minute)

	first, err := client.Run(t.Context(), Request{
		Input:    []acp.ContentBlock{acp.TextBlock("first")},
		History:  []Message{textMessage("user", "before first")},
		Settings: EinoSettings{Instructions: "answer briefly", LocalTools: []string{"filesystem"}},
	}, nil)
	require.NoError(t, err)
	firstPrompt := <-provider.prompt

	second, err := client.Run(t.Context(), Request{
		Session: &first.Session,
		Input:   []acp.ContentBlock{acp.TextBlock("second")},
		History: []Message{textMessage("user", "before second")},
	}, nil)
	require.NoError(t, err)
	secondPrompt := <-provider.prompt
	require.Equal(t, first.Session, second.Session)
	require.Equal(t, int32(1), provider.created.Load())
	require.Equal(t, int32(1), provider.opened.Load())
	require.Equal(t, int32(1), provider.initialized.Load())
	require.Equal(t, int32(2), provider.prompts.Load())
	firstPayload := einoPrompt(t, firstPrompt)
	require.Equal(t, []Message{textMessage("user", "before first")}, firstPayload.History)
	require.Equal(t, "answer briefly", firstPayload.Settings.Instructions)
	require.Equal(t, []string{"filesystem"}, firstPayload.Settings.LocalTools)
	require.Equal(t, "before second", einoPrompt(t, secondPrompt).History[0].Content)
}

func TestEinoMessageRedaction(t *testing.T) {
	provider := newEinoFixtureProvider(true)
	provider.messages = []Message{textMessage("user", "current"), decodeMessage(t, `{"role":"assistant","content":"reasoning leaked-token","extension":{"token":"leaked-token","id":9007199254740993}}`)}
	client, err := New(provider, Config{
		Cwd:    "/workspace",
		Launch: EinoLaunch(sandbox.Command{Argv: []string{"fixture"}}),
	})
	require.NoError(t, err)
	source := tokenSource(func(context.Context) (Token, error) {
		return Token{Value: "leaked-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
	})
	result, err := client.Run(t.Context(), Request{
		Input: []acp.ContentBlock{acp.TextBlock("current")},
		Model: ModelConfig{Name: "fixture", BaseURL: "https://model.example", Auth: EndpointCredential{Delivery: Internal, Source: source}},
	}, nil)
	require.NoError(t, err)
	require.Len(t, result.Messages, 2)
	require.Equal(t, "reasoning [redacted]", result.Messages[1].Content)
	raw, err := json.Marshal(result.Messages[1])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "leaked-token")
	require.Contains(t, string(raw), `"id":9007199254740993`)
}

func TestEinoMissingResult(t *testing.T) {
	provider := newEinoFixtureProvider(true)
	provider.sendMessages = false
	client := reusableClient(t, provider, 0)
	result, err := client.Run(t.Context(), Request{Input: []acp.ContentBlock{acp.TextBlock("current")}}, nil)
	require.ErrorIs(t, err, sandbox.ErrState)
	require.Equal(t, "native", result.Session.SessionID)
	require.Equal(t, sandbox.Confirmed, failureOutcome(t, err))
}

func TestEinoHistoryGuards(t *testing.T) {
	for name, tc := range map[string]struct {
		role string
		eino bool
		want error
	}{
		"invalid role":   {"unknown", true, sandbox.ErrInvalid},
		"generic worker": {"user", false, sandbox.ErrUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			provider := newEinoFixtureProvider(tc.eino)
			_, err := reusableClient(t, provider, 0).Run(t.Context(), Request{
				Input:   []acp.ContentBlock{acp.TextBlock("current")},
				History: []Message{textMessage(tc.role, "prior")},
			}, nil)
			require.ErrorIs(t, err, tc.want)
			require.Zero(t, provider.prompts.Load())
			if tc.eino {
				require.Zero(t, provider.created.Load())
				require.Zero(t, provider.opened.Load())
			}
		})
	}
}

func einoPrompt(t *testing.T, raw json.RawMessage) einowire.Prompt {
	t.Helper()
	var request acp.PromptRequest
	require.NoError(t, json.Unmarshal(raw, &request))
	payload, err := einowire.DecodePrompt(request.Meta)
	require.NoError(t, err)
	return payload
}

func failureOutcome(t *testing.T, err error) sandbox.Outcome {
	t.Helper()
	var failure *sandbox.Error
	require.ErrorAs(t, err, &failure)
	return failure.Outcome
}

func newEinoFixtureProvider(eino bool) *fixtureProvider {
	return &fixtureProvider{prompt: make(chan json.RawMessage, 8), eino: eino, sendMessages: true}
}

func TestWorkerContract(t *testing.T) {
	for name, caps := range map[string]map[string]any{
		"missing capabilities": {},
		"wrong version":        {"major": 2, "turn_id": true},
		"missing turn ID":      {"major": 1},
		"supported":            {"major": 1, "turn_id": true, "tool_events": true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newEinoFixtureProvider(true)
			p.workerCaps = caps
			p.serverMCP = make(chan json.RawMessage, 2)
			c := reusableClient(t, p, 0)
			req := Request{TurnID: "test", Input: []acp.ContentBlock{acp.TextBlock("test")}}
			_, err := c.Run(t.Context(), req, nil)
			if caps["major"] == 1 && caps["turn_id"] == true {
				require.NoError(t, err)
				return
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
		})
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

func textMessage(role, content string) Message {
	return Message{Role: einowire.Role(role), Content: content}
}

func decodeMessage(t *testing.T, raw string) Message {
	t.Helper()
	var m Message
	require.NoError(t, json.Unmarshal([]byte(raw), &m))
	return m
}

func TestModelEndpoint(t *testing.T) {
	for name, tc := range map[string]struct {
		model ModelConfig
		valid bool
	}{
		"preconfigured": {valid: true},
		"HTTP":          {model: ModelConfig{Name: "m", BaseURL: "http://local"}, valid: true},
		"HTTPS":         {model: ModelConfig{Name: "m", BaseURL: "https://local"}, valid: true},
		"null in name":  {model: ModelConfig{Name: "a\x00b", BaseURL: "https://local"}},
		"invalid URL":   {model: ModelConfig{Name: "m", BaseURL: "https://local/%"}},
		"user in URL":   {model: ModelConfig{Name: "m", BaseURL: "https://user@local"}},
		"fragment":      {model: ModelConfig{Name: "m", BaseURL: "https://local/#part"}},
		"other scheme":  {model: ModelConfig{Name: "m", BaseURL: "ftp://local"}},
	} {
		t.Run(name, func(t *testing.T) {
			if !tc.valid {
				assert.ErrorIs(t, ValidateEino(tc.model), sandbox.ErrInvalid)
				return
			}
			launch := EinoLaunch(sandbox.Command{Argv: []string{testWorker}})
			cmd, err := launch.Start(t.Context(), nil, fixtureRef, tc.model, Token{})
			require.NoError(t, err)
			assert.NotContains(t, cmd.Env, "ENCLAVE_MODEL_TOKEN")
		})
	}
}

func TestWorkerSettings(t *testing.T) {
	cmd := sandbox.Command{Argv: []string{testWorker}}
	_, err := WorkerLaunch(cmd, Request{History: []Message{}}, true)
	assert.ErrorIs(t, err, sandbox.ErrUnsupported)
	generic, err := WorkerLaunch(cmd, Request{}, true)
	require.NoError(t, err)
	got, err := generic.Start(t.Context(), nil, fixtureRef, ModelConfig{}, Token{})
	assert.NoError(t, err)
	assert.Equal(t, cmd, got)
	assert.ErrorIs(t, EinoLaunch(sandbox.Command{}).Validate(ModelConfig{}), sandbox.ErrInvalid)
	_, err = einoPromptMeta(Request{Settings: EinoSettings{Temperature: new(float32(math.NaN()))}})
	assert.Error(t, err)
	s := new(liveSession)
	assert.ErrorIs(t, s.validate(Text("hi"), nil, true), sandbox.ErrUnsupported)
}

func TestTurnMessages(t *testing.T) {
	for name, raw := range map[string]string{
		"missing messages": `{}`,
		"missing role":     `{"messages":[{}]}`,
		"orphan result":    `{"messages":[{"role":"tool","tool_call_id":"x"}]}`,
		"invalid JSON":     "{",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := einoMessages(acp.Meta{einowire.Key: json.RawMessage(raw)}, nil)
			assert.Error(t, err)
		})
	}
}
