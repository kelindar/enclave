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
	sandbox "github.com/kelindar/enclave/internal/driver"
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

func socketFixture(t *testing.T, serve func(*websocket.Conn, *http.Request)) *Client {
	t.Helper()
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

		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		serve(conn, r)
	})
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	client, err := New(Config{Endpoint: server.URL})
	require.NoError(t, err)
	return client
}

func TestTerminalFrames(t *testing.T) {
	client := socketFixture(t, func(conn *websocket.Conn, r *http.Request) {
		assert.Equal(t, "/v1/sprites/sprite-1/exec", r.URL.Path)
		assert.Equal(t, "true", r.URL.Query().Get("tty"))
		var resize struct {
			Type       string
			Cols, Rows uint16
		}
		if !assert.NoError(t, conn.ReadJSON(&resize)) {
			return
		}
		assert.Equal(t, "resize", resize.Type)
		assert.Equal(t, uint16(80), resize.Cols)
		assert.Equal(t, uint16(24), resize.Rows)
		kind, input, err := conn.ReadMessage()
		assert.NoError(t, err)
		assert.Equal(t, websocket.BinaryMessage, kind)
		assert.Equal(t, "command", string(input))
		assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session_info","session_id":"42","tty":true}`)))
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte("ready")))
		assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"exit","exit_code":7}`)))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	term, err := client.OpenTerminalWithOptions(ctx, testRef(), sandbox.Command{Argv: []string{"sh"}}, TerminalOptions{Cols: 80, Rows: 24})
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

func TestProcessFrames(t *testing.T) {
	client := socketFixture(t, func(conn *websocket.Conn, r *http.Request) {
		if r.URL.Path == "/v1/sprites/sprite-1/exec" {
			assert.False(t, r.URL.Query().Has("tty"))
			assert.Equal(t, "true", r.URL.Query().Get("stdin"))
		} else {
			assert.Equal(t, "/v1/sprites/sprite-1/exec/42", r.URL.Path)
		}
		for _, want := range [][]byte{{0, 'x'}, {4}} {
			kind, input, err := conn.ReadMessage()
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, websocket.BinaryMessage, kind)
			assert.Equal(t, want, input)
		}
		assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session_info","session_id":"42"}`)))
		for _, frame := range [][]byte{{1, 0, 2, 3, 255}, {2, 'e'}, {3, 7}} {
			assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, frame))
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	proc, err := client.OpenProcess(ctx, testRef(), sandbox.Command{Argv: []string{"cat"}})
	require.NoError(t, err)
	for i := range 2 {
		_, err = proc.Stdin().Write([]byte("x"))
		require.NoError(t, err)
		require.NoError(t, proc.Stdin().Close())
		out := make([]byte, 4)
		_, err = io.ReadFull(proc.Stdout(), out)
		require.NoError(t, err)
		require.Equal(t, []byte{0, 2, 3, 255}, out)
		stderr, err := io.ReadAll(proc.Stderr())
		require.NoError(t, err)
		require.Equal(t, "e", string(stderr))
		result, err := proc.Wait()
		require.NoError(t, err)
		require.Equal(t, new(7), result.ExitCode)
		ref := proc.(sandbox.ReferencedProcess).Ref()
		require.Equal(t, "42", ref.ID)
		require.NoError(t, proc.Close())
		if i == 0 {
			proc, err = client.AttachProcess(ctx, ref)
			require.NoError(t, err)
		}
	}
}

func TestExecStreamCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := socketFixture(t, func(conn *websocket.Conn, r *http.Request) {
		assert.False(t, r.URL.Query().Has("tty"))
		assert.Equal(t, "false", r.URL.Query().Get("stdin"))
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte{1, 'x'}))
		_, _, _ = conn.ReadMessage()
	})
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		_, err := client.ExecStream(ctx, testRef(), sandbox.Command{Argv: []string{"sleep", "10"}}, writer, nil)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	var first [1]byte
	_, err := io.ReadFull(reader, first[:])
	require.NoError(t, err)
	require.Equal(t, byte('x'), first[0])
	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation left stream blocked")
	}
}

func TestStaleProcessDoesNotDial(t *testing.T) {
	dialer := &fixtureDialer{}
	client, err := New(Config{Token: "secret", HTTPClient: &http.Client{Transport: spriteTransport(t, lookupReply("replacement"))}, WebSocketDialer: dialer})
	require.NoError(t, err)
	_, err = client.OpenProcess(t.Context(), testRef(), sandbox.Command{Argv: []string{"cat"}})
	require.ErrorIs(t, err, sandbox.ErrStale)
	require.Empty(t, dialer.url)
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
