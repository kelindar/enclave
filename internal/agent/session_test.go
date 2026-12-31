package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSession(t *testing.T) {
	p := &fixtureProvider{load: true}
	client := reusableClient(t, p, 0)
	s := client.NewSession(SessionRef{Sandbox: fixtureRef})
	ctx := t.Context()
	first, err := s.Run(ctx, Text("first"), func(e Event) error {
		if e.Type == SessionReady {
			require.Equal(t, *e.Session, s.Ref())
			_, err := s.Run(ctx, Text("overlap"), nil)
			require.ErrorIs(t, err, sandbox.ErrConflict)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, s.Ref().SessionID)
	next, err := s.Run(ctx, Text("next"), nil)
	require.NoError(t, err)
	require.Equal(t, first.Session, next.Session)
	reopened := client.NewSession(s.Ref())
	_, err = reopened.Run(ctx, Text("again"), nil)
	require.NoError(t, err)
	_, err = s.Run(ctx, Request{Sandbox: &fixtureRef}, nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	require.Zero(t, p.created.Load())
	require.Equal(t, int32(3), p.prompts.Load())
	require.Equal(t, int32(2), p.resumed.Load())
}

func TestSessionHistory(t *testing.T) {
	p := newEinoFixtureProvider(true)
	client := reusableClient(t, p, time.Minute)
	client.config.Launch.Eino = true
	s := client.NewSession(SessionRef{Sandbox: fixtureRef})
	for _, history := range []string{"original", "edited"} {
		t.Run(history, func(t *testing.T) {
			req := Text("continue")
			req.History = []Message{textMessage("user", history)}
			_, err := s.Run(t.Context(), req, nil)
			require.NoError(t, err)
			require.Equal(t, req.History, einoPrompt(t, <-p.prompt).History)
		})
	}
	_, err := s.Run(t.Context(), Text("missing history"), nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	require.Equal(t, int32(2), p.prompts.Load())
	require.Equal(t, int32(1), p.opened.Load())
}

func TestSessionPersistence(t *testing.T) {
	p := &fixtureProvider{}
	s := reusableClient(t, p, 0).NewSession(SessionRef{Sandbox: fixtureRef})
	_, err := s.Run(t.Context(), Text("first"), func(e Event) error {
		if e.Type == SessionReady {
			return errors.New("storage unavailable")
		}
		return nil
	})
	require.Error(t, err)
	require.NotEmpty(t, s.Ref().SessionID)
	require.Zero(t, p.prompts.Load())
}

func TestTextHistory(t *testing.T) {
	p := newEinoFixtureProvider(true)
	p.messages = []Message{
		textMessage("user", "first"),
		decodeMessage(t, `{"role":"assistant","content":"ok","extension":{"id":9007199254740993}}`),
	}
	client := reusableClient(t, p, time.Minute)
	client.config.Launch.Eino = true
	s := client.NewSession(SessionRef{Sandbox: fixtureRef})
	first, err := s.Run(t.Context(), Text("first"), nil)
	require.NoError(t, err)
	<-p.prompt
	_, err = s.Run(t.Context(), Text("second"), nil)
	require.NoError(t, err)
	require.Equal(t, p.messages, first.Messages)
	require.Equal(t, first.Messages, einoPrompt(t, <-p.prompt).History)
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
		req.History = []Message{
			{Role: "user", Parts: []einowire.Part{{Type: "text", Text: id}, {Type: "image_url", Image: &einowire.Media{URL: &url}}}},
			{Role: "assistant", ToolCalls: []einowire.ToolCall{{ID: "call-" + id, Type: "function", Name: lookupTool, Arguments: "{}"}}},
			{Role: "tool", ToolCallID: "call-" + id, Content: "edited-" + id},
			textMessage("assistant", "approved-"+id),
		}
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

func TestReadyEventIsolation(t *testing.T) {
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
	first.History = []Message{textMessage("user", "approved")}
	_, err = c.Run(ctx, first, nil)
	require.NoError(t, err)
	require.Equal(t, first.History, einoPrompt(t, <-p.prompt).History)
}

func TestSessionTargets(t *testing.T) {
	c := reusableClient(t, new(fixtureProvider), 0)
	s := c.NewSession(SessionRef{Sandbox: fixtureRef})
	for name, req := range map[string]Request{
		"create":           {Create: sandbox.CreateOptions{RequestID: "another"}},
		"existing session": {Session: &SessionRef{Sandbox: fixtureRef, SessionID: nativeSession}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Run(t.Context(), req, nil)
			assert.ErrorIs(t, err, sandbox.ErrInvalid)
		})
	}
}

func TestIncompleteHistory(t *testing.T) {
	for name, reason := range map[string]acp.StopReason{
		"interrupted":     acp.StopReasonCancelled,
		"unresolved call": acp.StopReasonEndTurn,
	} {
		t.Run(name, func(t *testing.T) {
			p := newEinoFixtureProvider(true)
			msg := Message{Role: einowire.Assistant, ToolCalls: []einowire.ToolCall{{ID: "pending", Name: lookupTool}}}
			meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Result[Message]{Messages: []Message{msg}}})
			require.NoError(t, err)
			p.responses = map[string]fixtureReply{"session/prompt": {Result: acp.PromptResponse{StopReason: reason, Meta: meta}}}
			client := reusableClient(t, p, time.Minute)
			client.config.Launch.Eino = true
			session := client.NewSession(SessionRef{Sandbox: fixtureRef})
			result, err := session.Run(t.Context(), Text("hi"), nil)
			if reason == acp.StopReasonCancelled {
				assert.NoError(t, err)
				assert.Nil(t, idleSession(t, client, result.Session))
			} else {
				assert.ErrorContains(t, err, "unresolved")
			}
			assert.Equal(t, reason, result.StopReason)
			assert.Empty(t, session.history)
		})
	}
}
