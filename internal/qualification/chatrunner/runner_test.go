package chatrunner

import (
	"context"
	"io"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/kelindar/enclave/agent"
	"github.com/stretchr/testify/assert"
)

func TestMissingInputs(t *testing.T) {
	for name, tc := range map[string]struct {
		id      string
		history []agent.Message
	}{
		"missing id": {"", []agent.Message{}}, "missing history": {"turn", nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Run(t.Context(), nil, nil, agent.Turn{ID: tc.id, History: tc.history})
			assert.ErrorContains(t, err, "execution ID and chat history")
		})
	}
}

type interrupted struct {
	Chat
	saveErr error
}

func (s interrupted) SaveSession(context.Context, agent.Ref) error     { return s.saveErr }
func (s interrupted) Publish(ctx context.Context, _ agent.Event) error { return ctx.Err() }
func (s interrupted) Turn(_ context.Context, _ agent.Turn, handlers ...func(agent.Event) error) (agent.Result, error) {
	err := handlers[0](agent.Event{Type: agent.SessionReady, Session: &agent.Ref{SessionID: "ready"}})
	return agent.Result{StopReason: acp.StopReasonCancelled}, err
}

func TestUncommittedTurns(t *testing.T) {
	for _, err := range []error{nil, io.ErrClosedPipe} {
		chat := interrupted{saveErr: err}
		result, got := Run(t.Context(), chat, chat, agent.Turn{ID: "cancel", History: []agent.Message{}})
		assert.ErrorIs(t, got, err)
		assert.False(t, result.Complete())
	}
}
