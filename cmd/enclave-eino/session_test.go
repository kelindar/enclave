package main

import (
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const invalidParams = "Invalid params"

func TestSessionLifecycle(t *testing.T) {
	w := &worker{sessions: make(map[acp.SessionId]*session)}
	cwd := t.TempDir()
	created, err := w.NewSession(t.Context(), acp.NewSessionRequest{Cwd: cwd})
	require.NoError(t, err)
	original := w.lookup(created.SessionId)
	require.NotNil(t, original)
	req := acp.ResumeSessionRequest{SessionId: created.SessionId, Cwd: cwd}
	_, err = w.ResumeSession(t.Context(), req)
	require.NoError(t, err)

	// Two simultaneous resumes may reach open before either session is visible.
	require.NoError(t, w.open(t.Context(), created.SessionId, cwd, nil))
	assert.Len(t, w.sessions, 1)
	assert.Same(t, original, w.lookup(created.SessionId))
	_, err = w.CloseSession(t.Context(), acp.CloseSessionRequest{SessionId: created.SessionId})
	require.NoError(t, err)
	assert.Empty(t, w.sessions)

	_, err = w.ResumeSession(t.Context(), req)
	require.NoError(t, err)
	assert.NotSame(t, original, w.lookup(created.SessionId))
	for range 2 {
		_, err = w.DeleteSession(t.Context(), acp.DeleteSessionRequest{SessionId: created.SessionId})
		require.NoError(t, err)
		assert.Empty(t, w.sessions)
	}
	_, err = w.ResumeSession(t.Context(), req)
	require.NoError(t, err)
	w.close()
	assert.Empty(t, w.sessions)
}

func TestSessionValidation(t *testing.T) {
	cwd := t.TempDir()
	invalid := acp.Meta{einowire.TurnKey: json.RawMessage("1")}
	for name, tc := range map[string]struct {
		resume  bool
		id      acp.SessionId
		cwd     string
		meta    acp.Meta
		servers []acp.McpServer
		want    string
	}{
		"new relative":      {cwd: "relative", want: "absolute cwd"},
		"new metadata":      {cwd: cwd, meta: invalid, want: invalidParams},
		"new server":        {cwd: cwd, servers: []acp.McpServer{{}}, want: "transport"},
		"resume metadata":   {resume: true, id: "id", cwd: cwd, meta: einowire.TurnMeta("invalid id"), want: invalidParams},
		"resume relative":   {resume: true, id: "id", cwd: "relative", want: "absolute cwd"},
		"resume missing id": {resume: true, cwd: cwd, want: "session ID"},
	} {
		t.Run(name, func(t *testing.T) {
			var w worker
			var err error
			if !tc.resume {
				_, err = w.NewSession(t.Context(), acp.NewSessionRequest{Cwd: tc.cwd, Meta: tc.meta, McpServers: tc.servers})
			} else {
				_, err = w.ResumeSession(t.Context(), acp.ResumeSessionRequest{SessionId: tc.id, Cwd: tc.cwd, Meta: tc.meta})
			}
			assert.ErrorContains(t, err, tc.want)
			assert.Empty(t, w.sessions)
		})
	}
}

func TestProtocol(t *testing.T) {
	var w worker
	for name, version := range map[string]acp.ProtocolVersion{"omitted": 0, "current": acp.ProtocolVersionNumber, "future": acp.ProtocolVersionNumber + 1} {
		t.Run(name, func(t *testing.T) {
			response, err := w.Initialize(t.Context(), acp.InitializeRequest{ProtocolVersion: version})
			require.NoError(t, err)
			assert.Equal(t, acp.ProtocolVersion(acp.ProtocolVersionNumber), response.ProtocolVersion)
			assert.NotNil(t, response.AgentCapabilities.SessionCapabilities.Resume)
		})
	}
	_, auth := w.Authenticate(t.Context(), acp.AuthenticateRequest{})
	_, logout := w.Logout(t.Context(), acp.LogoutRequest{})
	_, list := w.ListSessions(t.Context(), acp.ListSessionsRequest{})
	_, config := w.SetSessionConfigOption(t.Context(), acp.SetSessionConfigOptionRequest{})
	_, mode := w.SetSessionMode(t.Context(), acp.SetSessionModeRequest{})
	for name, err := range map[string]error{"authenticate": auth, "logout": logout, "session/list": list, "session/set_config_option": config, "session/set_mode": mode} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, acp.NewMethodNotFound(name), err)
		})
	}
}
