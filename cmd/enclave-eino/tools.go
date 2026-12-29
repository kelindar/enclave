package main

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

func localOrigin(enabled []string, name string) string {
	var origin string
	switch name {
	case "execute":
		origin = "shell"
	case "skill":
		origin = "skills"
	case "ls", "read_file", "write_file", "edit_file", "glob", "grep":
		origin = "filesystem"
	}
	if slices.Contains(enabled, origin) {
		return origin
	}
	return ""
}

func observeTools(enabled []string, send func(context.Context, acp.SessionNotification) error) compose.ToolMiddleware {
	start := func(ctx context.Context, in *compose.ToolInput, origin string) (func(error) error, error) {
		id := acp.ToolCallId(in.CallID)
		event := einowire.ToolEvent{ID: in.CallID, Name: in.Name, Origin: origin, Status: "in_progress"}
		meta, err := acp.NewMeta(map[string]any{einowire.ToolKey: event})
		if err != nil {
			return nil, err
		}
		if err := send(ctx, acp.SessionNotification{Meta: meta, Update: acp.StartToolCall(id, in.Name, acp.WithStartName(in.Name), acp.WithStartStatus(acp.ToolCallStatusInProgress))}); err != nil {
			return nil, err
		}
		began := time.Now()
		var once sync.Once
		return func(cause error) (err error) {
			once.Do(func() {
				event.DurationMS = time.Since(began).Milliseconds()
				status := acp.ToolCallStatusCompleted
				event.Status = "completed"
				if ctx.Err() != nil || errors.Is(cause, context.Canceled) {
					status = acp.ToolCallStatusFailed
					event.Status, event.Error = "cancelled", "tool cancelled"
				} else if cause != nil {
					status = acp.ToolCallStatusFailed
					event.Status, event.Error = "failed", "tool execution failed"
				}
				meta, err = acp.NewMeta(map[string]any{einowire.ToolKey: event})
				if err == nil {
					err = send(context.WithoutCancel(ctx), acp.SessionNotification{Meta: meta, Update: acp.UpdateToolCall(id, acp.WithUpdateStatus(status))})
				}
			})
			return err
		}, nil
	}
	return compose.ToolMiddleware{
		Invokable: func(next compose.InvokableToolEndpoint) compose.InvokableToolEndpoint {
			return func(ctx context.Context, in *compose.ToolInput) (*compose.ToolOutput, error) {
				origin := localOrigin(enabled, in.Name)
				if origin == "" {
					return next(ctx, in)
				}
				finish, err := start(ctx, in, origin)
				if err != nil {
					return nil, err
				}
				out, err := next(ctx, in)
				return out, errors.Join(err, finish(err))
			}
		},
		Streamable: func(next compose.StreamableToolEndpoint) compose.StreamableToolEndpoint {
			return func(ctx context.Context, in *compose.ToolInput) (*compose.StreamToolOutput, error) {
				origin := localOrigin(enabled, in.Name)
				if origin == "" {
					return next(ctx, in)
				}
				finish, err := start(ctx, in, origin)
				if err != nil {
					return nil, err
				}
				out, err := next(ctx, in)
				if err != nil {
					return nil, errors.Join(err, finish(err))
				}
				out.Result = schema.StreamReaderWithConvert(out.Result, func(v string) (string, error) { return v, nil },
					schema.WithErrWrapper(func(err error) error { return errors.Join(err, finish(err)) }),
					schema.WithOnEOF(func() (any, error) {
						if err := finish(nil); err != nil {
							return nil, err
						}
						return nil, io.EOF
					}))
				return out, nil
			}
		},
	}
}
