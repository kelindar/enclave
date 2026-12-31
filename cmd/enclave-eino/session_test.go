package main

import (
	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSessionLifecycle(t *testing.T) {
	w := &worker{sessions: make(map[acp.SessionId]*session)}
	_, err := w.NewSession(t.Context(), acp.NewSessionRequest{Cwd: "relative"})
	require.Error(t, err)
	cwd := t.TempDir()
	created, err := w.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	require.NoError(t, err)
	original := w.lookup(created.SessionId)
	require.NotNil(t, original)
	_, err = w.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionId: created.SessionId, Cwd: cwd})
	require.NoError(t, err)
	require.Len(t, w.sessions, 1)
	require.Same(t, original, w.lookup(created.SessionId))
	w.delete(created.SessionId)
	require.Empty(t, w.sessions)

	_, err = w.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionId: created.SessionId, Cwd: cwd})
	require.NoError(t, err)
	require.NotSame(t, original, w.lookup(created.SessionId))
	w.close()
	require.Empty(t, w.sessions)
}
