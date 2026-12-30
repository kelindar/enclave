// Package chatrunner illustrates the boundary between a chat service and Enclave.
// The service serializes executions per chat and owns storage and credentials.
package chatrunner

import (
	"context"
	"errors"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/agent"
)

// Chat persists the ready reference before dispatch and records each completed
// delta once, keyed by execution ID. Events include tool and permission updates.
type Chat interface {
	SaveSession(context.Context, agent.Ref) error
	Publish(context.Context, agent.Event) error
	Commit(context.Context, string, []*schema.Message) error
}

// Run executes one admitted turn. Supply a non-nil empty history for a new
// chat. Inspect the result on interruption. Never blindly retry a failed turn.
func Run(ctx context.Context, chat Chat, session *agent.Session, id string, input []acp.ContentBlock, history []*schema.Message) (agent.Result, error) {
	if id == "" || history == nil {
		return agent.Result{}, errors.New("execution ID and chat history are required")
	}
	result, err := session.Turn(ctx, agent.Turn{ID: id, Input: input, History: history}, agent.OnEvent(func(event agent.Event) error {
		if event.Type == agent.SessionReady {
			if err := chat.SaveSession(ctx, *event.Session); err != nil {
				return err
			}
		}
		return chat.Publish(ctx, event)
	}))
	if err != nil || !result.Complete() {
		return result, err
	}
	return result, chat.Commit(ctx, id, result.Messages)
}
