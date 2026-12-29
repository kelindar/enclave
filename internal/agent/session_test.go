package agent

import (
	"errors"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestSession(t *testing.T) {
	p := &fixtureProvider{load: true}
	client := reusableClient(t, p, 0)
	s := client.NewSession(fixtureRef)
	ctx := t.Context()
	_, err := client.OpenSession(s.Ref())
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	first, err := s.Run(ctx, Text("first"), func(e Event) error {
		if e.Type == SessionReady {
			require.Equal(t, *e.Session, s.Ref())
			_, err := s.Run(ctx, Text("overlap"), nil)
			require.ErrorIs(t, err, sandbox.ErrConflict)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, s.Ref().SessionID)
	next, err := s.Run(ctx, Text("next"), nil)
	require.NoError(t, err)
	require.Equal(t, first.Session, next.Session)
	reopened, err := client.OpenSession(s.Ref())
	require.NoError(t, err)
	_, err = reopened.Run(ctx, Text("again"), nil)
	require.NoError(t, err)
	_, err = s.Run(ctx, Request{Sandbox: &fixtureRef}, nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	require.Zero(t, p.created.Load())
	require.Equal(t, int32(3), p.prompts.Load())
	require.Equal(t, int32(2), p.resumed.Load())
}

func TestSessionHistory(t *testing.T) {
	p := newEinoFixtureProvider(true)
	client := reusableClient(t, p, time.Minute)
	client.config.Launch.Eino = true
	s := client.NewSession(fixtureRef)
	for _, history := range []string{"original", "edited"} {
		req := Text("continue")
		req.History = []*schema.Message{{Role: schema.User, Content: history}}
		_, err := s.Run(t.Context(), req, nil)
		require.NoError(t, err)
		require.Equal(t, req.History, einoPrompt(t, <-p.prompt).History)
	}
	_, err := s.Run(t.Context(), Text("missing history"), nil)
	require.ErrorIs(t, err, sandbox.ErrInvalid)
	require.Equal(t, int32(2), p.prompts.Load())
	require.Equal(t, int32(1), p.opened.Load())
}

func TestSessionPersistence(t *testing.T) {
	p := &fixtureProvider{}
	s := reusableClient(t, p, 0).NewSession(fixtureRef)
	_, err := s.Run(t.Context(), Text("first"), func(e Event) error {
		if e.Type == SessionReady {
			return errors.New("storage unavailable")
		}
		return nil
	})
	require.Error(t, err)
	require.NotEmpty(t, s.Ref().SessionID)
	require.Zero(t, p.prompts.Load())
}

func TestTextHistory(t *testing.T) {
	p := newEinoFixtureProvider(true)
	client := reusableClient(t, p, time.Minute)
	client.config.Launch.Eino = true
	s := client.NewSession(fixtureRef)
	first, err := s.Run(t.Context(), Text("first"), nil)
	require.NoError(t, err)
	<-p.prompt
	_, err = s.Run(t.Context(), Text("second"), nil)
	require.NoError(t, err)
	require.Equal(t, first.Messages, einoPrompt(t, <-p.prompt).History)
}
