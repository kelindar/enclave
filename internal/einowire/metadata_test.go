package einowire

import (
	"encoding/json"
	"testing"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func TestPrompt(t *testing.T) {
	decoded, err := DecodePrompt(acp.Meta{Key: json.RawMessage(`{"history":[],"settings":{"instructions":"be concise"}}`)})
	require.NoError(t, err)
	require.Empty(t, decoded.History)
	require.Equal(t, "be concise", decoded.Settings.Instructions)
	for _, invalid := range []string{`{}`, `{"history":null}`, `{"history":[null]}`, `{"history":[{"role":"unknown"}]}`, `{"history":[],"settings":{"local_tools":["browser"]}}`, `{"history":[],"settings":{"max_steps":-1}}`, `{"history":[],"settings":{"temperature":3}}`} {
		_, err := DecodePrompt(acp.Meta{Key: json.RawMessage(invalid)})
		require.Error(t, err, invalid)
	}
	_, err = DecodePrompt(nil)
	require.ErrorContains(t, err, "required")
}

func TestValidateMessages(t *testing.T) {
	call := schema.ToolCall{ID: "call-1", Type: "function", Function: schema.FunctionCall{Name: "lookup"}}
	for _, test := range []struct {
		name     string
		messages []*schema.Message
	}{
		{name: "unlinked result", messages: []*schema.Message{schema.ToolMessage("value", "missing")}},
		{name: "missing result ID", messages: []*schema.Message{{Role: schema.Tool}}},
		{name: "missing call ID", messages: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{Function: schema.FunctionCall{Name: "lookup"}}}}}},
		{name: "missing function name", messages: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{ID: "call-1"}}}}},
		{name: "unresolved call followed by user", messages: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}, schema.UserMessage("next"), schema.ToolMessage("value", "call-1")}},
		{name: "reused call ID", messages: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}, schema.ToolMessage("value", "call-1"), {Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}}},
		{name: "duplicate call", messages: []*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}, {Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}}},
		{name: "invalid input shape", messages: []*schema.Message{{Role: schema.User, UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeImageURL}}}}},
		{name: "invalid output shape", messages: []*schema.Message{{Role: schema.Assistant, AssistantGenMultiContent: []schema.MessageOutputPart{{Type: schema.ChatMessagePartTypeReasoning}}}}},
		{name: "invalid legacy shape", messages: []*schema.Message{{Role: schema.User, MultiContent: []schema.ChatMessagePart{{Type: schema.ChatMessagePartTypeImageURL}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Error(t, ValidateMessages(test.messages))
		})
	}
	require.NoError(t, ValidateMessages([]*schema.Message{
		{Role: schema.User, Content: "question"},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}},
		schema.ToolMessage("value", "call-1"),
	}))
	require.Error(t, ValidateHistory([]*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}}))
	require.NoError(t, ValidateMessages([]*schema.Message{{Role: schema.Assistant, ToolCalls: []schema.ToolCall{call}}}))
}
