package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestResourceRouting(t *testing.T) {
	const uri = "fixture://private"
	var denied, allowed atomic.Int32
	makeGateway := func(counter *atomic.Int32, deny bool) string {
		server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		server.AddResource(&mcp.Resource{URI: uri, Name: "private"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, Text: "private"}}}, nil
		})
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
		local := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "bad request", 400)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				var request struct{ Method string }
				if json.Unmarshal(body, &request) == nil && request.Method == "resources/read" {
					counter.Add(1)
					if deny {
						http.Error(w, "denied", http.StatusForbidden)
						return
					}
				}
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(local.Close)
		return local.URL
	}
	servers := []acp.McpServer{
		{Http: &acp.McpServerHttpInline{Name: "denied", Type: "http", Url: makeGateway(&denied, true)}},
		{Http: &acp.McpServerHttpInline{Name: "allowed", Type: "http", Url: makeGateway(&allowed, false)}},
	}
	connections, err := (&worker{}).connectMCP(t.Context(), servers)
	require.NoError(t, err)
	defer func() {
		for _, conn := range connections {
			_ = conn.session.Close()
		}
	}()
	link := &acp.ResourceLink{Uri: uri, Name: "attachment"}
	_, err = readResource(t.Context(), connections, link.Uri, link.Meta)
	require.Error(t, err)
	require.Zero(t, denied.Load())
	require.Zero(t, allowed.Load())
	link.Meta = acp.Meta{"enclave.dev/mcp-server": json.RawMessage(`"allowed"`)}
	resource, err := readResource(t.Context(), connections, link.Uri, link.Meta)
	require.NoError(t, err)
	require.Equal(t, "private", resource.Contents[0].Text)
	link.Meta = acp.Meta{"enclave.dev/mcp-server": json.RawMessage(`"denied"`)}
	_, err = readResource(t.Context(), connections, link.Uri, link.Meta)
	require.Error(t, err)
	var auth *acp.RequestError
	require.ErrorAs(t, err, &auth)
	require.Equal(t, -32000, auth.Code)
	require.Equal(t, int32(1), denied.Load())
	require.Equal(t, int32(1), allowed.Load(), "denied resource must never be sent to another gateway")
	link.Meta = acp.Meta{"enclave.dev/mcp-server": json.RawMessage(`"unknown"`)}
	_, err = readResource(t.Context(), connections, link.Uri, link.Meta)
	require.Error(t, err)
	require.Equal(t, int32(1), allowed.Load())
}
