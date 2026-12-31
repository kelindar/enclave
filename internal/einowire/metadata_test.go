package einowire

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTurnID(t *testing.T) {
	for name, tc := range map[string]struct {
		id    string
		valid bool
	}{
		"omitted":        {"", true},
		"printable":      {"!~", true},
		"maximum length": {strings.Repeat("a", 128), true},
		"too long":       {strings.Repeat("a", 129), false},
		"space":          {" ", false},
		"control":        {"\x7f", false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.valid, ValidTurnID(tc.id))
			if tc.id == "" {
				assert.Nil(t, TurnMeta(tc.id))
				return
			}
			var decoded string
			require.NoError(t, TurnMeta(tc.id).Get(TurnKey, &decoded))
			assert.Equal(t, tc.id, decoded)
		})
	}
}

func TestPrompt(t *testing.T) {
	decoded, err := DecodePrompt(acp.Meta{Key: json.RawMessage(`{"history":[],"settings":{"instructions":"be concise"}}`)})
	require.NoError(t, err)
	assert.Empty(t, decoded.History)
	assert.Equal(t, "be concise", decoded.Settings.Instructions)
	for name, invalid := range map[string]string{
		"invalid JSON":         "{",
		"omitted history":      "{}",
		"null history":         `{"history":null}`,
		"null message":         `{"history":[null]}`,
		"unknown role":         `{"history":[{"role":"unknown"}]}`,
		"unknown tool":         `{"history":[],"settings":{"local_tools":["browser"]}}`,
		"negative steps":       `{"history":[],"settings":{"max_steps":-1}}`,
		"negative temperature": `{"history":[],"settings":{"temperature":-1}}`,
		"high temperature":     `{"history":[],"settings":{"temperature":3}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodePrompt(acp.Meta{Key: json.RawMessage(invalid)})
			assert.Error(t, err)
		})
	}
	_, err = DecodePrompt(nil)
	assert.ErrorContains(t, err, "required")
	for _, value := range []float32{0, 2} {
		settings := Settings{MaxSteps: 1, Temperature: &value, LocalTools: []string{"filesystem", "shell", "skills"}}
		assert.NoError(t, Prompt{Settings: settings}.Validate())
	}
}

func TestValidateMessages(t *testing.T) {
	const callID = "call-1"
	call := Message{Role: Assistant, ToolCalls: []ToolCall{{ID: callID, Name: "lookup"}}}
	reply := Message{Role: Tool, ToolCallID: callID, Content: "value"}
	user := Message{Role: User, Content: "question"}
	for name, messages := range map[string][]Message{
		"tool with content parts":          {call, {Role: Tool, ToolCallID: callID, Parts: []Part{{Type: "text"}}}},
		"duplicate result":                 {call, reply, reply},
		"unlinked result":                  {reply},
		"missing result ID":                {{Role: Tool}},
		"missing call ID":                  {{Role: Assistant, ToolCalls: []ToolCall{{Name: "lookup"}}}},
		"missing function name":            {{Role: Assistant, ToolCalls: []ToolCall{{ID: callID}}}},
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
	data, err := os.ReadFile("testdata/transcript.json")
	require.NoError(t, err)
	var cases map[string]struct {
		Valid   bool
		Message Message
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateHistory([]Message{tc.Message})
			if tc.Valid {
				assert.NoError(t, err)
				return
			}
			assert.Error(t, err)
		})
	}
}
