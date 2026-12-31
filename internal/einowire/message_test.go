package einowire_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/kelindar/enclave/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageReplay(t *testing.T) {
	saved, err := os.ReadFile("testdata/history.json")
	require.NoError(t, err)
	var turn agent.Turn
	require.NoError(t, json.Unmarshal(saved, &turn.History))
	require.Len(t, turn.History, 3)
	user, assistant, reply := turn.History[0], turn.History[1], turn.History[2]
	assert.Equal(t, agent.User, user.Role)
	require.Len(t, user.Parts, 1)
	require.NotNil(t, user.Parts[0].Image)
	require.Len(t, assistant.ToolCalls, 1)
	assert.Equal(t, "lookup", assistant.ToolCalls[0].Name)
	assert.Equal(t, reply.ToolCallID, assistant.ToolCalls[0].ID)
	data, err := json.Marshal(turn.History)
	require.NoError(t, err)
	assert.JSONEq(t, string(saved), string(data))
	assert.Contains(t, string(data), "9007199254740993")

	turn.History[0].Content = "edited"
	user.Parts[0].Image.URL = new("new")
	assistant.ToolCalls[0].Arguments = `{"x":1}`
	result := agent.Result{Messages: turn.History}
	data, err = json.Marshal(result.Messages)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"content":"edited"`)
	assert.Contains(t, string(data), `"url":"new"`)
	assert.Contains(t, string(data), `"arguments":"{\"x\":1}"`)
	assert.Contains(t, string(data), `"detail":"high"`)
	assert.Contains(t, string(data), `"signature":"abc"`)
}

func TestMessageParts(t *testing.T) {
	for name, raw := range readMessages(t, "parts") {
		t.Run(name, func(t *testing.T) {
			var m agent.Message
			require.NoError(t, json.Unmarshal(raw, &m))
			assert.NotEmpty(t, m.Parts)
			data, err := json.Marshal(m)
			require.NoError(t, err)
			assert.JSONEq(t, string(raw), string(data))
		})
	}
}

func TestMalformedMessage(t *testing.T) {
	for name, raw := range readMessages(t, "malformed") {
		t.Run(name, func(t *testing.T) {
			original := agent.Message{Role: agent.User, Content: "keep"}
			m := original
			assert.Error(t, json.Unmarshal(raw, &m))
			assert.Equal(t, original, m)
		})
	}
}

func readMessages(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".json")
	require.NoError(t, err)
	var messages map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &messages))
	require.NotEmpty(t, messages)
	return messages
}

func TestSystemContent(t *testing.T) {
	message := agent.Message{Role: agent.System, Parts: []agent.Part{{Type: "text", Text: "hello"}}}
	data, err := json.Marshal(message)
	require.NoError(t, err)
	assert.JSONEq(t, `{"role":"system","content":"","multi_content":[{"type":"text","text":"hello"}]}`, string(data))
}
