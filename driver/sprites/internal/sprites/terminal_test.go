package sprites

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const errorFrame = `{"type":"error"}`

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
	transport := conformance.Transport(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, lookupReply("").Request, r.Method+" "+r.URL.Path)
		body := strings.NewReader(spriteRecord(testRef().ID, "running"))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body), Request: r}, nil
	})
	client, err := New(Config{Endpoint: conformance.Socket(t, serve), HTTPClient: &http.Client{Transport: transport}})
	require.NoError(t, err)
	return client
}

func TestTerminalFrames(t *testing.T) {
	client := socketFixture(t, func(conn *websocket.Conn, r *http.Request) {
		assert.Equal(t, "2026-12-01", r.Header.Get("Sprites-Api-Version"))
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
	assert.ErrorIs(t, term.Resize(1, 1), io.EOF)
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

func TestStaleProcess(t *testing.T) {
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

func TestControlFrames(t *testing.T) {
	for name, tc := range map[string]struct {
		frame   string
		code    *int
		session string
		want    error
	}{
		"known exit":       {frame: `control:{"type":"exit","code":7}`, code: new(7)},
		"terminal":         {frame: `{"type":"session_info","tty":true}`, want: sandbox.ErrUnknown},
		"missing identity": {frame: `{"type":"session_info"}`},
		"identity":         {frame: `{"type":"session_info","session_id":"42"}`, session: "42"},
		"rejected":         {frame: errorFrame, want: sandbox.ErrUnknown},
		"long":             {frame: strings.Repeat("a", 16385), want: sandbox.ErrUnknown},
		"bad JSON":         {frame: "{", want: sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			var observed string
			code, err := readControl(strings.NewReader(tc.frame), func(id string) { observed = id })
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.session, observed)
		})
	}
	_, err := readControl(iotest.ErrReader(io.ErrClosedPipe), nil)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	_, err = readControl(strings.NewReader(`{"type":"session_info","session_id":"42"}`), nil)
	assert.NoError(t, err)
}

func TestBinaryFrames(t *testing.T) {
	for name, body := range map[string]io.Reader{
		"missing tag":        strings.NewReader(""),
		"unknown tag":        strings.NewReader("\x07"),
		"extra exit byte":    strings.NewReader("\x03\x00\x00"),
		"interrupted exit":   io.MultiReader(strings.NewReader("\x03\x07"), iotest.ErrReader(io.ErrClosedPipe)),
		"interrupted output": io.MultiReader(strings.NewReader("\x01"), iotest.ErrReader(io.ErrClosedPipe)),
	} {
		t.Run(name, func(t *testing.T) {
			code, err := readBinary(body, [2]io.Writer{io.Discard, io.Discard})
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
			assert.Nil(t, code)
		})
	}
}

func TestTerminalErrors(t *testing.T) {
	for name, body := range map[string]string{"lost connection": "", "missing code": `{"type":"exit"}`, "rejected": errorFrame} {
		t.Run(name, func(t *testing.T) {
			c := socketFixture(t, func(conn *websocket.Conn, _ *http.Request) {
				assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("metadata")))
				if body != "" {
					assert.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(body)))
				}
			})
			term, err := c.OpenTerminal(t.Context(), testRef(), sandbox.Command{Argv: []string{"sh"}})
			require.NoError(t, err)
			_, err = io.ReadAll(term)
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
			_, err = term.Write([]byte("ls"))
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
			_, err = term.Write(nil)
			assert.NoError(t, err)
			assert.ErrorIs(t, term.Resize(1, 1), sandbox.ErrUnknown)
			assert.ErrorIs(t, term.Resize(0, 1), sandbox.ErrInvalid)
			assert.ErrorIs(t, term.Resize(1, 0), sandbox.ErrInvalid)
			_, err = term.Read(make([]byte, 1))
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
			assert.NoError(t, term.Close())
			assert.NoError(t, term.Close())
		})
	}
}

func readUntilClose(conn *websocket.Conn, _ *http.Request) {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func TestTerminalClose(t *testing.T) {
	c := socketFixture(t, readUntilClose)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ref := sandbox.CommandRef{Sandbox: testRef(), ID: "42"}
	session, err := c.AttachTerminal(ctx, ref)
	require.NoError(t, err)
	cancel()
	_, err = io.ReadAll(session)
	assert.ErrorIs(t, err, context.Canceled)
	session, err = c.AttachTerminal(t.Context(), ref)
	require.NoError(t, err)
	assert.NoError(t, session.Close())
	_, err = session.Write([]byte("ls"))
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	term, ok := session.(*terminal)
	require.True(t, ok)
	assert.ErrorIs(t, term.fail(io.EOF), io.ErrClosedPipe)
}

func TestWriteFailures(t *testing.T) {
	cmd := sandbox.Command{Argv: []string{"sh"}}
	for name, run := range map[string]func(*Client) error{
		"initial dimensions": func(c *Client) error {
			_, err := c.OpenTerminalWithOptions(t.Context(), testRef(), cmd, TerminalOptions{Rows: 1, Cols: 1})
			return err
		},
		"terminal input": func(c *Client) error {
			term, err := c.OpenTerminal(t.Context(), testRef(), cmd)
			require.NoError(t, err)
			_, err = term.Write([]byte("ls"))
			assert.NoError(t, term.Close())
			return err
		},
		"process input": func(c *Client) error {
			p, err := c.OpenProcess(t.Context(), testRef(), cmd)
			require.NoError(t, err)
			_, err = p.Stdin().Write([]byte("ls"))
			assert.NoError(t, p.Close())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := socketFixture(t, readUntilClose)
			dialer := conformance.FailSocketWrite(0)
			c.wsDialer = &dialer
			err := run(c)
			assert.ErrorIs(t, err, io.ErrClosedPipe)
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
		})
	}
}

type handshakeDialer struct {
	websocket.Dialer
	headersOnly bool
}

func (d *handshakeDialer) DialContext(ctx context.Context, endpoint string, headers http.Header) (*websocket.Conn, *http.Response, error) {
	conn, resp, err := d.Dialer.DialContext(ctx, endpoint, headers)
	if err != nil {
		return nil, nil, err
	}
	if err := resp.Body.Close(); err != nil {
		return nil, nil, err
	}
	if d.headersOnly {
		return conn, &http.Response{Header: resp.Header}, nil
	}
	return conn, nil, nil
}

func TestHandshake(t *testing.T) {
	cmd := sandbox.Command{Argv: []string{"sh"}}
	for _, headersOnly := range []bool{false, true} {
		c := socketFixture(t, func(conn *websocket.Conn, _ *http.Request) {
			assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte{3, 7}))
		})
		c.wsDialer = &handshakeDialer{headersOnly: headersOnly}
		result, err := c.Exec(t.Context(), testRef(), cmd)
		require.NoError(t, err)
		assert.Equal(t, new(7), result.ExitCode)
	}
	for status, kind := range map[int]error{403: sandbox.ErrAuth, 501: sandbox.ErrUnsupported} {
		resp := &http.Response{StatusCode: status, Header: http.Header{"Fly-Request-Id": {"req"}}}
		err := terminalDialError(resp, websocket.ErrBadHandshake)
		assert.ErrorIs(t, err, kind)
		var failure *sandbox.Error
		require.ErrorAs(t, err, &failure)
		assert.Equal(t, "req", failure.RequestID)
	}
	c := spriteRoutes(t, lookupReply(testRef().ID))
	c.auth = func(req *http.Request) error {
		if req.URL.Scheme == "wss" {
			return io.ErrClosedPipe
		}
		return nil
	}
	_, err := c.Exec(t.Context(), testRef(), cmd)
	assert.ErrorIs(t, err, sandbox.ErrAuth)
	_, err = c.ExecStream(t.Context(), testRef(), sandbox.Command{}, nil, nil)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}
