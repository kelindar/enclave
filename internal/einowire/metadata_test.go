package einowire

import (
	"encoding/json"
	"testing"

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
	call := Message{Role: Assistant, ToolCalls: []ToolCall{{ID: "call-1", Name: "lookup"}}}
	reply := Message{Role: Tool, ToolCallID: "call-1", Content: "value"}
	user := Message{Role: User, Content: "question"}
	for name, messages := range map[string][]Message{
		"unlinked result":                  {reply},
		"missing result ID":                {{Role: Tool}},
		"missing call ID":                  {{Role: Assistant, ToolCalls: []ToolCall{{Name: "lookup"}}}},
		"missing function name":            {{Role: Assistant, ToolCalls: []ToolCall{{ID: "call-1"}}}},
		"unresolved call followed by user": {call, user, reply},
		"reused call ID":                   {call, reply, call},
		"duplicate call":                   {{Role: Assistant, ToolCalls: []ToolCall{call.ToolCalls[0], call.ToolCalls[0]}}},
		"invalid input shape":              {{Role: User, Parts: []Part{{Type: "image_url"}}}},
		"invalid output shape":             {{Role: Assistant, Parts: []Part{{Type: "reasoning"}}}},
	} {
		t.Run(name, func(t *testing.T) { require.Error(t, ValidateMessages(messages)) })
	}
	require.NoError(t, ValidateMessages([]Message{user, call, reply}))
	require.Error(t, ValidateHistory([]Message{call}))
	require.NoError(t, ValidateMessages([]Message{call}))
}

func TestTranscriptParts(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"role":"user","multi_content":[{"type":"image_url"}]}`, false},
		{`{"role":"assistant","user_input_multi_content":[{"type":"text"}]}`, false},
		{`{"role":"user","multi_content":[{"type":"image_url","image_url":{"uri":"file://x"}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"image_url","image":{"base64data":"AA=="}}]}`, true},
		{`{"role":"assistant","assistant_output_multi_content":[{"type":"reasoning","reasoning":{"text":"ok"}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"tool_search_result","tool_search_result":{}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"image_url","image":{"url":"x","base64data":"AA=="}}]}`, false},
		{`{"role":"assistant","assistant_output_multi_content":[{"type":"text","image":{"url":"x"}}]}`, false},
		{`{"role":"system","tool_call_id":"unexpected"}`, false},
		{`{"role":"user","tool_calls":[{"id":"unexpected"}]}`, false},
	} {
		var m Message
		err := json.Unmarshal([]byte(tc.raw), &m)
		if err == nil {
			err = ValidateHistory([]Message{m})
		}
		require.Equal(t, tc.valid, err == nil, tc.raw)
	}
}
