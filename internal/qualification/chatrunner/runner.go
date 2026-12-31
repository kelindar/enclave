// Package chatrunner illustrates the boundary between a chat service and Enclave.
// The service serializes executions per chat and owns storage and credentials.
package chatrunner

import (
	"context"
	"errors"

	"github.com/kelindar/enclave/agent"
)

// Chat persists the ready reference before dispatch and records each completed
// delta once, keyed by execution ID. Events include tool and permission updates.
type Chat interface {
	SaveSession(context.Context, agent.Ref) error
	Publish(context.Context, agent.Event) error
	Commit(context.Context, string, []agent.Message) error
}

// Session is the part of agent.Session used by the chat service.
type Session interface {
	Turn(context.Context, agent.Turn, ...func(agent.Event) error) (agent.Result, error)
}

// Run executes one admitted turn. Supply a non-nil empty history for a new
// chat. Inspect the result on interruption. Never blindly retry a failed turn.
func Run(ctx context.Context, chat Chat, session Session, turn agent.Turn) (agent.Result, error) {
	if turn.ID == "" || turn.History == nil {
		return agent.Result{}, errors.New("execution ID and chat history are required")
	}
	result, err := session.Turn(ctx, turn, func(event agent.Event) error {
		if event.Type == agent.SessionReady {
			if err := chat.SaveSession(ctx, *event.Session); err != nil {
				return err
			}
		}
		return chat.Publish(ctx, event)
	})
	if err != nil || !result.Complete() {
		return result, err
	}
	return result, chat.Commit(ctx, turn.ID, result.Messages)
}
