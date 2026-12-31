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
	call := json.RawMessage(`{"role":"assistant","tool_calls":[{"id":"call-1","function":{"name":"lookup"}}]}`)
	reply := json.RawMessage(`{"role":"tool","tool_call_id":"call-1","content":"value"}`)
	user := json.RawMessage(`{"role":"user","content":"question"}`)
	for name, messages := range map[string][]json.RawMessage{
		"unlinked result":                  {reply},
		"missing result ID":                {json.RawMessage(`{"role":"tool"}`)},
		"missing call ID":                  {json.RawMessage(`{"role":"assistant","tool_calls":[{"function":{"name":"lookup"}}]}`)},
		"missing function name":            {json.RawMessage(`{"role":"assistant","tool_calls":[{"id":"call-1"}]}`)},
		"unresolved call followed by user": {call, user, reply},
		"reused call ID":                   {call, reply, call},
		"duplicate call":                   {json.RawMessage(`{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"lookup"}},{"id":"a","function":{"name":"lookup"}}]}`)},
		"invalid input shape":              {json.RawMessage(`{"role":"user","user_input_multi_content":[{"type":"image_url"}]}`)},
		"invalid output shape":             {json.RawMessage(`{"role":"assistant","assistant_output_multi_content":[{"type":"reasoning"}]}`)},
		"invalid legacy shape":             {json.RawMessage(`{"role":"user","multi_content":[{"type":"image_url"}]}`)},
		"invalid JSON":                     {json.RawMessage(`{`)},
	} {
		t.Run(name, func(t *testing.T) { require.Error(t, ValidateMessages(messages)) })
	}
	require.NoError(t, ValidateMessages([]json.RawMessage{user, call, reply}))
	require.Error(t, ValidateHistory([]json.RawMessage{call}))
	require.NoError(t, ValidateMessages([]json.RawMessage{call}))
}

func TestTranscriptParts(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"role":"user","multi_content":[{"type":"image_url","image_url":{"uri":"file://x"}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"image_url","image":{"base64data":"AA=="}}]}`, true},
		{`{"role":"assistant","assistant_output_multi_content":[{"type":"reasoning","reasoning":{"text":"ok"}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"tool_search_result","tool_search_result":{}}]}`, true},
		{`{"role":"user","user_input_multi_content":[{"type":"image_url","image":{"url":"x","base64data":"AA=="}}]}`, false},
		{`{"role":"assistant","assistant_output_multi_content":[{"type":"text","image":{"url":"x"}}]}`, false},
		{`{"role":"system","tool_call_id":"unexpected"}`, false},
		{`{"role":"user","tool_calls":[{"id":"unexpected"}]}`, false},
	} {
		err := ValidateHistory([]json.RawMessage{json.RawMessage(tc.raw)})
		require.Equal(t, tc.valid, err == nil, tc.raw)
	}
}
