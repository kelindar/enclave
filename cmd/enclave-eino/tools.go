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

const (
	shellTools = "shell"
	fileTools  = "filesystem"
	skillTools = "skills"
)

func localOrigin(enabled []string, name string) string {
	var origin string
	switch name {
	case "execute":
		origin = shellTools
	case "skill":
		origin = skillTools
	case "ls", "read_file", "write_file", "edit_file", "glob", "grep":
		origin = fileTools
	}
	if slices.Contains(enabled, origin) {
		return origin
	}
	return ""
}

type toolNotifier func(context.Context, acp.SessionNotification) error

func (send toolNotifier) update(ctx context.Context, event einowire.ToolEvent, update acp.SessionUpdate) error {
	var meta acp.Meta
	if err := meta.Set(einowire.ToolKey, event); err != nil {
		return err
	}
	return send(ctx, acp.SessionNotification{Meta: meta, Update: update})
}

func (send toolNotifier) start(ctx context.Context, in *compose.ToolInput, origin string) (func(error) error, error) {
	id := acp.ToolCallId(in.CallID)
	event := einowire.ToolEvent{ID: in.CallID, Name: in.Name, Origin: origin, Status: "in_progress"}
	update := acp.StartToolCall(id, in.Name, acp.WithStartName(in.Name), acp.WithStartStatus(acp.ToolCallStatusInProgress))
	if err := send.update(ctx, event, update); err != nil {
		return nil, err
	}

	began := time.Now()
	var once sync.Once
	return func(cause error) (err error) {
		once.Do(func() {
			event.DurationMS = time.Since(began).Milliseconds()
			status := acp.ToolCallStatusFailed
			switch {
			case ctx.Err() != nil || errors.Is(cause, context.Canceled):
				event.Status, event.Error = "cancelled", "tool cancelled"
			case cause != nil:
				event.Status, event.Error = "failed", "tool execution failed"
			default:
				status = acp.ToolCallStatusCompleted
				event.Status = "completed"
			}
			err = send.update(context.WithoutCancel(ctx), event, acp.UpdateToolCall(id, acp.WithUpdateStatus(status)))
		})
		return err
	}, nil
}

func observeTools(enabled []string, send toolNotifier) compose.ToolMiddleware {
	return compose.ToolMiddleware{
		Invokable: func(next compose.InvokableToolEndpoint) compose.InvokableToolEndpoint {
			return func(ctx context.Context, in *compose.ToolInput) (*compose.ToolOutput, error) {
				origin := localOrigin(enabled, in.Name)
				if origin == "" {
					return next(ctx, in)
				}
				finish, err := send.start(ctx, in, origin)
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
				finish, err := send.start(ctx, in, origin)
				if err != nil {
					return nil, err
				}
				out, err := next(ctx, in)
				if err != nil {
					return nil, errors.Join(err, finish(err))
				}
				out.Result = observeStream(out.Result, finish)
				return out, nil
			}
		},
	}
}

func observeStream(stream *schema.StreamReader[string], finish func(error) error) *schema.StreamReader[string] {
	return schema.StreamReaderWithConvert(stream, func(v string) (string, error) { return v, nil },
		schema.WithErrWrapper(func(err error) error { return errors.Join(err, finish(err)) }),
		schema.WithOnEOF(func() (any, error) {
			if err := finish(nil); err != nil {
				return nil, err
			}
			return nil, io.EOF
		}))
}
