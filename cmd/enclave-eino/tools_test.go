package main

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	started     = "in_progress"
	completed   = "completed"
	failed      = "failed"
	executeTool = "execute"
	lookupTool  = "lookup"
)

func TestOverlappingLocalEvents(t *testing.T) {
	events := make(chan acp.SessionNotification, 4)
	middleware := observeTools([]string{fileTools}, func(_ context.Context, n acp.SessionNotification) error { events <- n; return nil })
	release := make(chan struct{})
	call := middleware.Invokable(func(ctx context.Context, _ *compose.ToolInput) (*compose.ToolOutput, error) {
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
		assert.Equal(t, started, read().Status)
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	end := read()
	assert.Equal(t, "cancel", end.ID)
	assert.Equal(t, "cancelled", end.Status)
	close(release)
	require.Error(t, <-done)
	end = read()
	assert.Equal(t, "fail", end.ID)
	assert.Equal(t, failed, end.Status)
	assert.NotContains(t, end.Error, "private")
	assert.Empty(t, events)
}

func TestToolNotifications(t *testing.T) {
	for mode, stream := range map[string]bool{"invoke/": false, "stream/": true} {
		for name, tc := range map[string]struct {
			tool     string
			failAt   int
			cause    error
			wantErr  error
			statuses []string
		}{
			"disabled":        {tool: lookupTool},
			"start rejected":  {tool: executeTool, failAt: 1, wantErr: io.ErrClosedPipe, statuses: []string{started}},
			"end rejected":    {tool: executeTool, failAt: 2, wantErr: io.ErrClosedPipe, statuses: []string{started, completed}},
			"success":         {tool: executeTool, statuses: []string{started, completed}},
			"cancelled tool":  {tool: executeTool, cause: context.Canceled, wantErr: context.Canceled, statuses: []string{started, "cancelled"}},
			"execution error": {tool: executeTool, cause: io.ErrUnexpectedEOF, wantErr: io.ErrUnexpectedEOF, statuses: []string{started, failed}},
		} {
			t.Run(mode+name, func(t *testing.T) {
				var statuses []string
				mw := observeTools([]string{shellTools}, func(_ context.Context, n acp.SessionNotification) error {
					var event einowire.ToolEvent
					require.NoError(t, n.Meta.Get(einowire.ToolKey, &event))
					statuses = append(statuses, event.Status)
					if len(statuses) == tc.failAt {
						return io.ErrClosedPipe
					}
					return nil
				})
				err := callTool(t, mw, &compose.ToolInput{Name: tc.tool, CallID: "x"}, stream, tc.cause)
				assert.ErrorIs(t, err, tc.wantErr)
				assert.Equal(t, tc.statuses, statuses)
			})
		}
	}
}

func callTool(t *testing.T, mw compose.ToolMiddleware, in *compose.ToolInput, stream bool, cause error) error {
	t.Helper()
	if !stream {
		call := mw.Invokable(func(context.Context, *compose.ToolInput) (*compose.ToolOutput, error) { return nil, cause })
		_, err := call(t.Context(), in)
		return err
	}
	call := mw.Streamable(func(context.Context, *compose.ToolInput) (*compose.StreamToolOutput, error) {
		if cause != nil {
			return nil, cause
		}
		return &compose.StreamToolOutput{Result: schema.StreamReaderFromArray([]string{"row"})}, nil
	})
	out, err := call(t.Context(), in)
	if err != nil {
		return err
	}
	defer out.Result.Close()
	row, err := out.Result.Recv()
	require.NoError(t, err)
	assert.Equal(t, "row", row)
	_, err = out.Result.Recv()
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
