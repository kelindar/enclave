package sprites

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fixtureDialer struct {
	url     string
	headers http.Header
}

func (d *fixtureDialer) DialContext(_ context.Context, endpoint string, headers http.Header) (*websocket.Conn, *http.Response, error) {
	d.url, d.headers = endpoint, headers.Clone()
	return nil, nil, errors.New("fixture dial failure")
}

func TestTerminalDial(t *testing.T) {
	cmd := sandbox.Command{Argv: []string{"bash", "-lc", "echo hi"}, Dir: "/work", Env: map[string]string{"B": "two", "A": "one"}}
	for _, tc := range []struct {
		name, path string
		query      url.Values
		attach     bool
	}{
		{"open", "/exec", url.Values{
			"cmd": {"bash", "-lc", "echo hi"}, "env": {"A=one", "B=two"},
			"tty": {"true"}, "stdin": {"true"}, "dir": {"/work"}, "path": {"bash"},
		}, false},
		{"attach", "/exec/session-1", url.Values{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialer := &fixtureDialer{}
			client, err := New(Config{Token: "secret", HTTPClient: &http.Client{Transport: spriteTransport(t, lookupReply("sprite-1"))}, WebSocketDialer: dialer})
			require.NoError(t, err)
			if tc.attach {
				_, err = client.AttachTerminal(t.Context(), sandbox.CommandRef{Sandbox: testRef(), ID: "session-1"})
			} else {
				_, err = client.OpenTerminal(t.Context(), testRef(), cmd)
			}
			assert.ErrorIs(t, err, sandbox.ErrTemporary)
			parsed, err := url.Parse(dialer.url)
			require.NoError(t, err)
			assert.Equal(t, "wss", parsed.Scheme)
			assert.Equal(t, "/v1/sprites/sprite-1"+tc.path, parsed.Path)
			assert.Equal(t, tc.query, parsed.Query())
			assert.Equal(t, "Bearer secret", dialer.headers.Get("Authorization"))
		})
	}
}

func TestTerminalFrames(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("loopback listener unavailable")
	}
	require.NoError(t, err)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sprites/sprite-1" {
			_, _ = io.WriteString(w, spriteRecord("sprite-1", "running"))
			return
		}
		assert.Equal(t, "/v1/sprites/sprite-1/exec", r.URL.Path)
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		kind, input, err := conn.ReadMessage()
		assert.NoError(t, err)
		assert.Equal(t, websocket.BinaryMessage, kind)
		assert.Equal(t, "command", string(input))
		assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session_info","session_id":"42","tty":true}`)))
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte("ready")))
		assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"exit","exit_code":7}`)))
	})
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	client, err := New(Config{Endpoint: server.URL})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	term, err := client.OpenTerminal(ctx, testRef(), sandbox.Command{Argv: []string{"sh"}})
	require.NoError(t, err)
	defer term.Close()
	_, err = io.Copy(term, strings.NewReader("command"))
	require.NoError(t, err)
	output, err := io.ReadAll(term)
	require.NoError(t, err)
	assert.Equal(t, "ready", string(output))
	assert.Equal(t, "42", term.(SessionTerminal).SessionID())
	code, ok := term.ExitCode()
	assert.True(t, ok)
	assert.Equal(t, 7, code)
}

type message struct {
	kind    int
	payload []byte
}

type messageFixture []message

func (f *messageFixture) NextReader() (int, io.Reader, error) {
	if len(*f) == 0 {
		return 0, nil, io.EOF
	}
	frame := (*f)[0]
	*f = (*f)[1:]
	return frame.kind, bytes.NewReader(frame.payload), nil
}

func TestExecMessages(t *testing.T) {
	t.Run("marker bytes in stdout stay in stdout", func(t *testing.T) {
		frames := messageFixture{{websocket.TextMessage, []byte("control:ready")}, {websocket.BinaryMessage, []byte{1, 0, 2, 3, 7, 0xff}}, {websocket.BinaryMessage, []byte{2, 'e'}}, {websocket.BinaryMessage, []byte{3, 42}}}
		var stdout, stderr bytes.Buffer
		result, err := readExecMessagesWithSession(&frames, &stdout, &stderr, nil)
		require.NoError(t, err)
		require.Equal(t, new(42), result.ExitCode)
		assert.Equal(t, []byte{0, 2, 3, 7, 0xff}, stdout.Bytes())
		assert.Equal(t, "e", stderr.String())
	})

	t.Run("malformed exit is unknown", func(t *testing.T) {
		frames := messageFixture{{websocket.TextMessage, []byte(`{"type":"exit"}`)}}
		result, err := readExecMessagesWithSession(&frames, nil, nil, nil)
		assert.ErrorIs(t, err, sandbox.ErrUnknown)
		assert.Nil(t, result.ExitCode)
	})
}
