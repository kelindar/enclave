package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EinoGateway is the deterministic model and MCP gateway used by the local
// worker and disposable remote sandbox checks.
type EinoGateway struct {
	CustomHeaders                       bool
	LocalTool                           bool
	Calls, Reads, AuthFailures          atomic.Int32
	SawHistory, SawAttachment, SawImage atomic.Bool
	Blocked                             chan struct{}
	turn                                atomic.Int32
}

func (g *EinoGateway) Handler() http.Handler {
	g.Blocked = make(chan struct{}, 1)
	tools := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	mcp.AddTool(tools, &mcp.Tool{Name: "lookup", Description: "Return the current fixture value"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		g.Calls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("fixture-value-%d", g.turn.Load())}}}, nil, nil
	})
	for _, item := range []*mcp.ResourceContents{
		{URI: "fixture://attachment", MIMEType: "text/plain", Text: "attachment-content"},
		{URI: "fixture://image", MIMEType: "image/png", Blob: []byte{137, 80, 78, 71, 13, 10, 26, 10}},
	} {
		tools.AddResource(&mcp.Resource{URI: item.URI, Name: item.URI, MIMEType: item.MIMEType}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			g.Reads.Add(1)
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{item}}, nil
		})
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return tools }, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token := g.token(r, "X-MCP-Key")
		if token != "fixture-mcp-1" && token != "fixture-mcp-2" {
			http.Error(w, "invalid MCP token", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(body))
			var request struct{ Method string }
			if json.Unmarshal(body, &request) == nil && request.Method == "tools/call" && token != fmt.Sprintf("fixture-mcp-%d", generation(g.turn.Load())) {
				http.Error(w, "stale MCP token", http.StatusUnauthorized)
				return
			}
		}
		mcpHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/v1/chat/completions", g.model)
	return mux
}

func (g *EinoGateway) model(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Model    string
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != "fixture" || len(request.Messages) == 0 {
		http.Error(w, "invalid model request", http.StatusBadRequest)
		return
	}
	last := request.Messages[len(request.Messages)-1]
	content := string(last.Content)
	if strings.Contains(content, "auth-turn") {
		g.AuthFailures.Add(1)
		http.Error(w, "credential expired", http.StatusUnauthorized)
		return
	}
	if strings.Contains(content, "cancel-turn") {
		g.Blocked <- struct{}{}
		<-r.Context().Done()
		return
	}
	if last.Role == "user" {
		var number int32
		for n := int32(1); n <= 3; n++ {
			if strings.Contains(content, fmt.Sprintf("turn %d", n)) {
				number = n
				break
			}
		}
		if number == 0 {
			http.Error(w, "unexpected turn", http.StatusBadRequest)
			return
		}
		if number > 1 {
			previous := fmt.Sprintf("fixture-value-%d", number-1)
			found := false
			for _, message := range request.Messages[:len(request.Messages)-1] {
				found = found || strings.Contains(string(message.Content), previous)
				if strings.Contains(string(message.Content), "caller-history") {
					g.SawHistory.Store(true)
				}
			}
			if !found {
				http.Error(w, "missing caller history", http.StatusBadRequest)
				return
			}
		}
		if strings.Contains(content, "attachment-content") {
			g.SawAttachment.Store(true)
		}
		if strings.Contains(content, "data:image/png;base64,") {
			g.SawImage.Store(true)
		}
		g.turn.Store(number)
	}
	number := g.turn.Load()
	callSuffix := fmt.Sprint(number)
	if g.LocalTool {
		callSuffix = r.Header.Get("X-Enclave-Turn-ID")
	}
	if g.token(r, "X-Model-Key") != fmt.Sprintf("fixture-model-%d", generation(number)) {
		http.Error(w, "invalid model token", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if g.LocalTool && last.Role == "user" {
		chunk(w, map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "local_" + callSuffix, "type": "function", "function": map[string]any{"name": "execute", "arguments": `{"command":"printf local-ok"}`}}}}, nil)
		chunk(w, map[string]any{}, "tool_calls")
	} else if last.Role == "user" || g.LocalTool && last.Role == "tool" && strings.Contains(content, "local-ok") {
		chunk(w, map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_" + callSuffix, "type": "function", "function": map[string]any{"name": "lookup", "arguments": "{}"}}}}, nil)
		chunk(w, map[string]any{}, "tool_calls")
	} else if last.Role == "tool" && strings.Contains(content, fmt.Sprintf("fixture-value-%d", number)) {
		chunk(w, map[string]any{"role": "assistant", "content": "fixture-"}, nil)
		chunk(w, map[string]any{"content": fmt.Sprintf("value-%d", number)}, nil)
		chunk(w, map[string]any{}, "stop")
	} else {
		return
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func (g *EinoGateway) token(r *http.Request, header string) string {
	if g.CustomHeaders {
		if r.Header.Get("Authorization") == "" {
			return r.Header.Get(header)
		}
		return ""
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return token
}

func generation(turn int32) int32 {
	if turn >= 3 {
		return 2
	}
	return 1
}

func chunk(w io.Writer, delta map[string]any, finish any) {
	data, _ := json.Marshal(map[string]any{"id": "fixture", "object": "chat.completion.chunk", "created": 1, "model": "fixture", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}
