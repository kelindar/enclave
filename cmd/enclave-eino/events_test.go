package main

import (
	"context"
	"errors"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/require"
)

func TestTurnTermination(t *testing.T) {
	for _, tc := range []struct {
		finish    string
		err       error
		cancelled bool
		want      acp.StopReason
	}{
		{finish: "stop", want: acp.StopReasonEndTurn},
		{finish: "length", want: acp.StopReasonMaxTokens},
		{finish: "content_filter", want: acp.StopReasonRefusal},
		{finish: "refusal", want: acp.StopReasonRefusal},
		{finish: "tool_calls", err: adk.ErrExceedMaxIterations, want: acp.StopReasonMaxTurnRequests},
		{finish: "stop", cancelled: true, want: acp.StopReasonCancelled},
		{finish: ""},
		{finish: "unknown"},
		{finish: "stop", err: errors.New("transport failure")},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if tc.cancelled {
			cancel()
		}
		collector := turnCollector{}
		require.NoError(t, collector.add(ctx, &worker{}, "test", &schema.Message{Role: schema.Assistant, Content: "output", ResponseMeta: &schema.ResponseMeta{FinishReason: tc.finish}}))
		result, err := collector.result(ctx, tc.err)
		cancel()
		if tc.want == "" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			require.Equal(t, tc.want, result.StopReason)
		}
	}
}

func TestOverlappingLocalEvents(t *testing.T) {
	events := make(chan acp.SessionNotification, 4)
	middleware := observeTools([]string{"filesystem"}, func(_ context.Context, n acp.SessionNotification) error { events <- n; return nil })
	release := make(chan struct{})
	call := middleware.Invokable(func(ctx context.Context, in *compose.ToolInput) (*compose.ToolOutput, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return nil, errors.New("private tool details")
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	for id, c := range map[string]context.Context{"cancel": ctx, "fail": t.Context()} {
		go func() { _, err := call(c, &compose.ToolInput{Name: "read_file", CallID: id}); done <- err }()
	}
	read := func() einowire.ToolEvent {
		n := <-events
		var e einowire.ToolEvent
		require.NoError(t, n.Meta.Get(einowire.ToolKey, &e))
		return e
	}
	for range 2 {
		require.Equal(t, "in_progress", read().Status)
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	end := read()
	require.Equal(t, "cancel", end.ID)
	require.Equal(t, "cancelled", end.Status)
	close(release)
	require.Error(t, <-done)
	end = read()
	require.Equal(t, "fail", end.ID)
	require.Equal(t, "failed", end.Status)
	require.NotContains(t, end.Error, "private")
	require.Empty(t, events)
}
