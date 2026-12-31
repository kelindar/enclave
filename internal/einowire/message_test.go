package einowire_test

import (
	"encoding/json"
	"testing"

	"github.com/kelindar/enclave/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageReplay(t *testing.T) {
	const saved = `[
 {"role":"user","content":"before","user_input_multi_content":[{"type":"image_url","image":{"url":"old","detail":"high"},"extra":{"index":1}}]},
 {"role":"assistant","content":"","tool_calls":[{"id":"id","type":"function","function":{"name":"lookup","arguments":"{}","signature":"abc"},"index":0}],"extension":{"id":9007199254740993}},
 {"role":"tool","content":"answer","tool_call_id":"id"}
 ]`
	var turn agent.Turn
	require.NoError(t, json.Unmarshal([]byte(saved), &turn.History))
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
	assert.JSONEq(t, saved, string(data))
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
	for _, raw := range []string{
		`{"role":"user","content":"","multi_content":[{"type":"text","text":"old"}],"user_input_multi_content":[{"type":"text","text":"new"}]}`,
		`{"role":"user","content":"","multi_content":[{"type":"image_url","image_url":{"uri":"file://legacy"}}]}`,
		`{"role":"assistant","content":"","assistant_output_multi_content":[{"type":"reasoning","reasoning":{"text":"ok","signature":"signed"}}]}`,
	} {
		var m agent.Message
		require.NoError(t, json.Unmarshal([]byte(raw), &m))
		require.NotEmpty(t, m.Parts)
		data, err := json.Marshal(m)
		require.NoError(t, err)
		assert.JSONEq(t, raw, string(data))
	}
}
