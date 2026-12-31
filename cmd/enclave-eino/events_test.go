package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const finishStop = "stop"

func TestTurnTermination(t *testing.T) {
	failure := errors.New("transport failure")
	for name, tc := range map[string]struct {
		finish    string
		err       error
		cancelled bool
		want      acp.StopReason
	}{
		"end":                {finish: finishStop, want: acp.StopReasonEndTurn},
		"truncated":          {finish: "length", want: acp.StopReasonMaxTokens},
		"tokens":             {finish: "MAX_TOKENS", want: acp.StopReasonMaxTokens},
		"filtered":           {finish: "content_filter", want: acp.StopReasonRefusal},
		"refused":            {finish: "refusal", want: acp.StopReasonRefusal},
		"tool calls":         {finish: "tool_calls", want: acp.StopReasonMaxTurnRequests},
		"function":           {finish: "function_call", want: acp.StopReasonMaxTurnRequests},
		"iteration limit":    {finish: finishStop, err: adk.ErrExceedMaxIterations, want: acp.StopReasonMaxTurnRequests},
		"cancelled context":  {cancelled: true, err: failure, want: acp.StopReasonCancelled},
		"cancelled model":    {finish: "canceled", want: acp.StopReasonCancelled},
		"missing":            {},
		"unsupported reason": {finish: "unknown"},
		"transport":          {finish: finishStop, err: failure},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			c := turnCollector{}
			message := &schema.Message{Role: schema.Assistant, Content: "output", ResponseMeta: &schema.ResponseMeta{FinishReason: tc.finish}}
			require.NoError(t, c.add(ctx, &worker{}, "test", message))
			result, err := c.result(ctx, tc.err)
			switch {
			case tc.want != "":
				require.NoError(t, err)
				assert.Equal(t, tc.want, result.StopReason)
			case tc.err != nil:
				assert.ErrorIs(t, err, tc.err)
			default:
				assert.ErrorContains(t, err, "terminal reason")
			}
		})
	}
}

func recordingWorker(t *testing.T, out io.Writer) *worker {
	t.Helper()
	w, start := newWorker(out, strings.NewReader(""))
	t.Cleanup(func() {
		start()
		<-w.peer.Done()
		w.close()
	})
	return w
}

func TestReadMessage(t *testing.T) {
	assistant := &schema.Message{Role: schema.Assistant, ReasoningContent: "plan", Content: "answer"}
	tool := schema.ToolMessage("internal", "id")
	for name, tc := range map[string]struct {
		message *schema.Message
		stream  bool
		role    schema.RoleType
		visible bool
	}{
		"empty":            {},
		"empty stream":     {stream: true},
		"thought and text": {message: assistant, visible: true},
		"chunk role":       {stream: true, message: assistant, visible: true},
		"stream role":      {stream: true, role: schema.Assistant, message: &schema.Message{Content: "answer"}, visible: true},
		"tool":             {message: tool},
		"tool stream":      {stream: true, message: tool, role: schema.Tool},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			w := recordingWorker(t, &buf)
			output := &adk.MessageVariant{Message: tc.message, IsStreaming: tc.stream, Role: tc.role}
			if tc.stream {
				output.MessageStream = schema.StreamReaderFromArray([]*schema.Message{nil, tc.message})
			}
			got, err := w.readMessage(t.Context(), "test", output)
			require.NoError(t, err)
			assert.Equal(t, tc.message, got)
			if !tc.visible {
				assert.Empty(t, buf.String())
				return
			}
			assert.Contains(t, buf.String(), "answer")
			if tc.message.ReasoningContent != "" {
				assert.Contains(t, buf.String(), "plan")
				assert.Less(t, strings.Index(buf.String(), "plan"), strings.Index(buf.String(), "answer"))
			}
		})
	}
}

func TestCollector(t *testing.T) {
	var buf bytes.Buffer
	w := recordingWorker(t, &buf)
	c := turnCollector{startedTools: make(map[string]bool), local: []string{shellTools}}
	usage := &schema.TokenUsage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
	meta := &schema.ResponseMeta{Usage: usage, FinishReason: finishStop}
	call := schema.ToolCall{ID: "remote", Function: schema.FunctionCall{Name: lookupTool, Arguments: "{}"}}
	msg := schema.AssistantMessage("", []schema.ToolCall{{}, call, call, {ID: "on-device", Function: schema.FunctionCall{Name: executeTool}}})
	msg.ResponseMeta = meta
	reply := schema.ToolMessage("found", call.ID)
	end := &schema.Message{Role: schema.Assistant, ResponseMeta: meta}
	iter, gen := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
	gen.Send(nil)
	gen.Send(&adk.AgentEvent{})
	gen.Send(&adk.AgentEvent{Output: &adk.AgentOutput{}})
	for _, m := range []*schema.Message{nil, schema.UserMessage("ignored"), msg, reply, end} {
		gen.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: &adk.MessageVariant{Message: m}}})
	}
	gen.Close()
	require.NoError(t, c.collect(t.Context(), w, "test", iter))
	result, err := c.result(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, &acp.Usage{InputTokens: 4, OutputTokens: 6, TotalTokens: 10}, result.Usage)
	assert.Equal(t, []*schema.Message{msg, reply, end}, c.messages)
	assert.Equal(t, 2, strings.Count(buf.String(), "\n"))
	assert.Contains(t, buf.String(), lookupTool)
	assert.Contains(t, buf.String(), "found")
	assert.NotContains(t, buf.String(), executeTool)
}

func TestEventErrors(t *testing.T) {
	w := recordingWorker(t, io.Discard)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	thought := &schema.Message{Role: schema.Assistant, ReasoningContent: "reason"}
	msg := schema.AssistantMessage("", []schema.ToolCall{{ID: "a", Function: schema.FunctionCall{Name: lookupTool, Arguments: "{}"}}})
	for name, output := range map[string]*adk.MessageVariant{
		"text stream": {IsStreaming: true, MessageStream: schema.StreamReaderFromArray([]*schema.Message{thought})},
		"tool start":  {Message: msg},
	} {
		t.Run(name, func(t *testing.T) {
			c := turnCollector{startedTools: make(map[string]bool)}
			iter, gen := adk.NewAsyncIteratorPair[*adk.AgentEvent]()
			gen.Send(&adk.AgentEvent{Output: &adk.AgentOutput{MessageOutput: output}})
			gen.Close()
			var reqErr *acp.RequestError
			require.ErrorAs(t, c.collect(ctx, w, "test", iter), &reqErr)
			assert.Equal(t, -32603, reqErr.Code)
		})
	}
	t.Run("no peer", func(t *testing.T) {
		var detached worker
		c := turnCollector{startedTools: map[string]bool{"a": true}}
		reply := schema.ToolMessage("saved", "a")
		require.NoError(t, detached.emitText(t.Context(), "test", thought))
		require.NoError(t, c.add(t.Context(), &detached, "test", reply))
		assert.Equal(t, []*schema.Message{reply}, c.messages)
	})
	t.Run("stream error", func(t *testing.T) {
		stream, writer := schema.Pipe[*schema.Message](1)
		writer.Send(nil, io.ErrUnexpectedEOF)
		writer.Close()
		_, err := w.readMessage(t.Context(), "test", &adk.MessageVariant{IsStreaming: true, MessageStream: stream})
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
	t.Run("invalid metadata", func(t *testing.T) {
		_, err := turnResult(acp.StopReasonEndTurn, []*schema.Message{{Extra: map[string]any{"bad": make(chan int)}}}, nil)
		assert.ErrorContains(t, err, einowire.Key)
	})
}
