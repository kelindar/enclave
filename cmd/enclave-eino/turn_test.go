package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
	"time"
)

func TestModelTermination(t *testing.T) {
	gateway := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) == 0 {
			http.Error(w, "invalid input", 400)
			return
		}
		finish := request.Messages[len(request.Messages)-1].Content
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"fixture","object":"chat.completion.chunk","created":1,"model":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`+"\n\n")
		fmt.Fprintf(w, `data: {"id":"fixture","object":"chat.completion.chunk","created":1,"model":"fixture","choices":[{"index":0,"delta":{},"finish_reason":%q}]}`+"\n\ndata: [DONE]\n\n", finish)
	}))
	defer gateway.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn, _, stop := startWorker(t, ctx, gateway.URL)
	defer stop()
	_, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: 1})
	require.NoError(t, err)
	session, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir()})
	require.NoError(t, err)
	meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Prompt{History: []einowire.Message{}}})
	require.NoError(t, err)
	for _, tc := range []struct {
		finish string
		want   acp.StopReason
	}{{"length", acp.StopReasonMaxTokens}, {"content_filter", acp.StopReasonRefusal}, {"stop", acp.StopReasonEndTurn}} {
		response, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(tc.finish)}, Meta: meta})
		require.NoError(t, err)
		require.Equal(t, tc.want, response.StopReason)
		var result einowire.Result[*schema.Message]
		require.NoError(t, response.Meta.Get(einowire.Key, &result))
		require.Equal(t, "partial", result.Messages[len(result.Messages)-1].Content)
	}
}
