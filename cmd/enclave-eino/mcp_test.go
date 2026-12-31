package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	resourceURI   = "fixture://private"
	httpTransport = "http"
	fixtureName   = "fixture"
)

func mcpGateway(t *testing.T, deny string, reads *atomic.Int32) acp.McpServer {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: fixtureName, Version: "1"}, nil)
	server.AddResource(&mcp.Resource{URI: resourceURI, Name: "private"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: resourceURI, Text: "private"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	local := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var request struct{ Method string }
		if err != nil || json.Unmarshal(body, &request) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if request.Method == "resources/read" {
			reads.Add(1)
		}
		if request.Method == deny && deny != "" {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(local.Close)
	name := "allowed"
	if deny != "" {
		name = "restricted"
	}
	return acp.McpServer{Http: &acp.McpServerHttpInline{Name: name, Type: httpTransport, Url: local.URL}}
}

func TestResourceRouting(t *testing.T) {
	var denied, allowed atomic.Int32
	servers := []acp.McpServer{mcpGateway(t, "resources/read", &denied), mcpGateway(t, "", &allowed)}
	s, err := newSession(t.Context(), t.TempDir(), servers)
	require.NoError(t, err)
	defer s.close()
	for name, tc := range map[string]struct {
		server        string
		want          string
		reads, denied int32
	}{
		"ambiguous":    {want: "requires an explicit MCP server"},
		"invalid name": {server: "42", want: invalidParams},
		"empty name":   {server: `""`, want: invalidParams},
		"unknown":      {server: `"unknown"`, want: "unknown MCP server"},
		"requested":    {server: `"allowed"`, reads: 1},
		"no fallback":  {server: `"restricted"`, denied: 1, want: "Authentication required"},
	} {
		t.Run(name, func(t *testing.T) {
			allowed.Store(0)
			denied.Store(0)
			link := acp.ResourceLinkBlock("attachment", resourceURI)
			if tc.server != "" {
				link.ResourceLink.Meta = acp.Meta{mcpServerKey: json.RawMessage(tc.server)}
			}
			msg, err := s.userMessage(t.Context(), []acp.ContentBlock{link})
			assert.Equal(t, tc.reads, allowed.Load())
			assert.Equal(t, tc.denied, denied.Load())
			if tc.want == "" {
				require.NoError(t, err)
				assert.Equal(t, schema.UserMessage("private"), msg)
				return
			}
			require.ErrorContains(t, err, tc.want)
			if tc.denied != 0 {
				var auth *acp.RequestError
				require.ErrorAs(t, err, &auth)
				assert.Equal(t, -32000, auth.Code)
			}
		})
	}
}

func TestMCPSetup(t *testing.T) {
	var reads atomic.Int32
	server := mcpGateway(t, "", &reads)
	missing := acp.McpServer{Stdio: &acp.McpServerStdio{Command: "/missing-executable", Name: "exec"}}
	for name, tc := range map[string]struct {
		servers []acp.McpServer
		want    string
	}{
		"unnamed":    {[]acp.McpServer{{Stdio: &acp.McpServerStdio{}}}, "unique MCP"},
		"duplicate":  {[]acp.McpServer{server, server}, "unique MCP"},
		"connection": {[]acp.McpServer{missing}, "missing-executable"},
		"discovery":  {[]acp.McpServer{mcpGateway(t, "tools/list", &reads)}, "Authentication required"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := newSession(t.Context(), t.TempDir(), tc.servers)
			assert.Nil(t, s)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestMCPTransport(t *testing.T) {
	const url = "https://mcp.example"
	for name, tc := range map[string]struct {
		server acp.McpServer
		want   mcp.Transport
	}{
		"missing":    {},
		"bad http":   {server: acp.McpServer{Http: &acp.McpServerHttpInline{}}},
		"bad sse":    {server: acp.McpServer{Sse: &acp.McpServerSseInline{}}},
		"streamable": {acp.McpServer{Http: &acp.McpServerHttpInline{Url: url, Name: fixtureName}}, &mcp.StreamableClientTransport{}},
		"sse":        {acp.McpServer{Sse: &acp.McpServerSseInline{Url: url, Name: fixtureName}}, &mcp.SSEClientTransport{}},
		"stdio":      {acp.McpServer{Stdio: &acp.McpServerStdio{Name: fixtureName, Command: "/server", Args: []string{"arg"}, Env: []acp.EnvVariable{{Name: "MODE", Value: "test"}}}}, &mcp.CommandTransport{}},
	} {
		t.Run(name, func(t *testing.T) {
			id, transport, err := mcpTransport(tc.server)
			if tc.want == nil {
				assert.Error(t, err)
				assert.Nil(t, transport)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, fixtureName, id)
			assert.IsType(t, tc.want, transport)
			if stdio, ok := transport.(*mcp.CommandTransport); ok {
				assert.Equal(t, []string{"/server", "arg"}, stdio.Command.Args)
				assert.Contains(t, stdio.Command.Env, "MODE=test")
			}
		})
	}
}

func TestPromptParts(t *testing.T) {
	var s session
	msg, err := s.userMessage(t.Context(), []acp.ContentBlock{acp.TextBlock("before"), acp.ImageBlock("AQ==", "image/png"), acp.TextBlock("after")})
	require.NoError(t, err)
	assert.Empty(t, msg.Content)
	require.Len(t, msg.UserInputMultiContent, 3)
	assert.Equal(t, "before", msg.UserInputMultiContent[0].Text)
	assert.Equal(t, "after", msg.UserInputMultiContent[2].Text)
	assert.Equal(t, "AQ==", *msg.UserInputMultiContent[1].Image.Base64Data)
	for name, kind := range map[string]schema.ChatMessagePartType{
		"audio/wav":       schema.ChatMessagePartTypeAudioURL,
		"video/mp4":       schema.ChatMessagePartTypeVideoURL,
		"application/pdf": schema.ChatMessagePartTypeFileURL,
	} {
		t.Run(name, func(t *testing.T) {
			var parts promptParts
			parts.resource([]*mcp.ResourceContents{nil, {Text: "caption"}, {MIMEType: "text/plain", Blob: []byte("plain")}, {MIMEType: name, Blob: []byte{1}}})
			require.Len(t, parts, 3)
			assert.Equal(t, "caption", parts[0].Text)
			assert.Equal(t, "plain", parts[1].Text)
			assert.Equal(t, kind, parts[2].Type)
			body, err := json.Marshal(parts[2])
			require.NoError(t, err)
			assert.Contains(t, string(body), "AQ==")
			assert.Contains(t, string(body), name)
		})
	}
}
