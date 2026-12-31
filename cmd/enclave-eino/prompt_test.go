package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// doubleDecode matches the v0.3.0 worker. Keep it as a compatibility and performance baseline.
func doubleDecode(meta acp.Meta) (prompt, error) {
	sdk, err := einowire.DecodePrompt(meta)
	if err != nil {
		return prompt{}, err
	}
	var native struct {
		History []*schema.Message `json:"history"`
	}
	err = meta.Get(einowire.Key, &native)
	return prompt{History: native.History, Settings: sdk.Settings}, err
}

func TestDecodePrompt(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"empty", `{"history":[]}`, true},
		{"empty lists", `{"history":[{"role":"user","multi_content":[],"user_input_multi_content":[]}]}`, true},
		{"settings", `{"history":[],"settings":{"instructions":"hello","max_steps":2,"temperature":0.2,"local_tools":["shell"]}}`, true},
		{"tools", `{"history":[{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"read","arguments":"{}"},"extra":{"signature":"abc"}}]},{"role":"tool","tool_call_id":"a","content":"ok","tool_name":"read"}]}`, true},
		{"media", `{"history":[{"role":"user","multi_content":[{"type":"image_url","image_url":{"uri":"file://x"}}],"user_input_multi_content":[{"type":"image_url","image":{"base64data":"YQ==","detail":"high"}},{"type":"file_url","file":{"url":"x","name":"doc"}},{"type":"tool_search_result","tool_search_result":{}}]},{"role":"assistant","assistant_output_multi_content":[{"type":"reasoning","reasoning":{"text":"ok","signature":"abc"}},{"type":"audio_url","audio":{"url":"x"}},{"type":"video_url","video":{"url":"y"}}],"extra":{"model":"test"}}]}`, true},
		{"missing", `{}`, false},
		{"null", `{"history":[null]}`, false},
		{"settings invalid", `{"history":[],"settings":{"local_tools":["unknown"]}}`, false},
		{"unresolved", `{"history":[{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"read"}}]}]}`, false},
		{"unlinked", `{"history":[{"role":"tool","tool_call_id":"a"}]}`, false},
		{"wrong role", `{"history":[{"role":"assistant","user_input_multi_content":[{"type":"text"}]}]}`, false},
		{"conflicting sources", `{"history":[{"role":"user","user_input_multi_content":[{"type":"file_url","file":{"url":"x","base64data":"AA=="}}]}]}`, false},
		{"missing media", `{"history":[{"role":"user","multi_content":[{"type":"image_url"}]}]}`, false},
		{"misplaced legacy", `{"history":[{"role":"user","user_input_multi_content":[{"type":"text","image_url":{"url":"x"}}]}]}`, false},
		{"misplaced output", `{"history":[{"role":"assistant","assistant_output_multi_content":[{"type":"text","file":{"url":"x"}}]}]}`, false},
		{"misplaced reasoning", `{"history":[{"role":"user","user_input_multi_content":[{"type":"text","reasoning":{}}]}]}`, false},
		{"missing reasoning", `{"history":[{"role":"assistant","assistant_output_multi_content":[{"type":"reasoning"}]}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := acp.Meta{einowire.Key: json.RawMessage(tc.raw)}
			want, err := doubleDecode(meta)
			require.Equal(t, tc.valid, err == nil)
			got, err := decodePrompt(meta)
			if !tc.valid {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func promptHistory(n int, kind string) []einowire.Message {
	var out []einowire.Message
	for i := 0; i < n; i += 4 {
		user := einowire.Message{Role: einowire.User, Content: "Review the proposed patch and verify the result."}
		if kind == "image" && i == 0 {
			user.Content = ""
			user.Parts = []einowire.Part{{Type: "text", Text: "Inspect this screenshot."}, {Type: "image_url", Image: &einowire.Media{MIMEType: "image/png", Base64Data: new(strings.Repeat("AQID", 32768))}}}
		}
		answer := einowire.Message{Role: einowire.Assistant, Content: strings.Repeat("The patch passes all package tests. ", 8)}
		if kind == "text" {
			out = append(out, user, answer, user, answer)
			continue
		}
		id := "call-" + string(rune('A'+i/4))
		call := einowire.ToolCall{ID: id, Type: "function", Name: "shell", Arguments: `{"command":"go test ./..."}`}
		out = append(out, user,
			einowire.Message{Role: einowire.Assistant, ToolCalls: []einowire.ToolCall{call}},
			einowire.Message{Role: einowire.Tool, ToolCallID: id, Content: strings.Repeat("ok example.org/package 0.033s\n", 32)},
			answer)
	}
	return out
}

func BenchmarkDecodePrompt(b *testing.B) {
	for _, tc := range []struct {
		name, kind string
		n          int
	}{{"text4", "text", 4}, {"tools40", "tools", 40}, {"tools200", "tools", 200}, {"image40", "image", 40}} {
		b.Run(tc.name, func(b *testing.B) {
			meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: promptHistory(tc.n, tc.kind)}})
			require.NoError(b, err)
			want, err := doubleDecode(meta)
			require.NoError(b, err)
			got, err := decodePrompt(meta)
			require.NoError(b, err)
			require.Equal(b, want, got)
			for _, variant := range []struct {
				name   string
				decode func(acp.Meta) (prompt, error)
			}{{"double", doubleDecode}, {"single", decodePrompt}} {
				b.Run(variant.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if _, err := variant.decode(meta); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
}
