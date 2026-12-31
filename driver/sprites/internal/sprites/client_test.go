package sprites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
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

func spriteTransport(t *testing.T, exchanges ...conformance.Exchange) conformance.Transport {
	return conformance.HTTP(t, http.Header{"Authorization": {"Bearer secret"}}, exchanges...)
}

func spriteRoutes(t *testing.T, exchanges ...conformance.Exchange) *Client {
	t.Helper()
	client, err := New(Config{Token: "secret", HTTPClient: &http.Client{Transport: spriteTransport(t, exchanges...)}})
	require.NoError(t, err)
	return client
}

func createReply(response string) conformance.Exchange {
	return conformance.Exchange{Request: "POST /v1/sprites", JSON: `{"name":"sprite-1"}`, Status: http.StatusCreated, Response: response}
}

func lookupReply(id string) conformance.Exchange {
	return conformance.Exchange{Request: "GET /v1/sprites/sprite-1", Response: spriteRecord(id, "running")}
}

func testRef() sandbox.SandboxRef {
	return sandbox.SandboxRef{Provider: provider, ID: "sprite-1", Name: "sprite-1"}
}

func spriteRecord(id, status string) string {
	return `{"id":"` + id + `","name":"sprite-1","status":"` + status + `"}`
}

func liveClient(t *testing.T) *Client {
	t.Helper()
	conformance.RequireLive(t, "SPRITES_TOKEN")
	client, err := New(Config{Token: os.Getenv("SPRITES_TOKEN")})
	require.NoError(t, err)
	return client
}

func TestReferenceAcrossClients(t *testing.T) {
	created := spriteRecord("sprite-1", "cold")
	first := spriteRoutes(t, createReply(created))
	ref, err := first.Create(t.Context(), sandbox.CreateOptions{RequestID: "sprite-1"})
	require.NoError(t, err)
	require.Equal(t, testRef(), ref)
	raw, err := json.Marshal(ref)
	require.NoError(t, err)
	var saved sandbox.SandboxRef
	require.NoError(t, json.Unmarshal(raw, &saved))
	second := spriteRoutes(t, conformance.Exchange{Request: "GET /v1/sprites/sprite-1", Response: created})
	status, err := second.Status(t.Context(), saved)
	require.NoError(t, err)
	assert.Equal(t, sandbox.Status{State: sandbox.Stopped, Native: "cold"}, status)
}

func TestCreateRecovery(t *testing.T) {
	client := spriteRoutes(t, createReply(""), lookupReply("sprite-1"))
	unresolved, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: "sprite-1"})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Empty(t, unresolved.ID)
	reconciled, err := client.ResolveName(t.Context(), unresolved.Name)
	require.NoError(t, err)
	assert.Equal(t, testRef(), reconciled)
}

func TestCreateDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		body               string
		transportErr       error
		message, requestID string
		outcome            sandbox.Outcome
	}{
		{"account", http.StatusPaymentRequired, `{"detail":"private response","request_id":"req-402"}`, nil, "HTTP 402 Payment Required", "req-402", sandbox.Rejected},
		{"server", http.StatusServiceUnavailable, `{"error":{"message":"private response","request_id":"req-503"}}`, nil, "HTTP 503 Service Unavailable", "req-503", sandbox.Unknown},
		{"transport", 0, "", io.ErrUnexpectedEOF, "no HTTP response", "", sandbox.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := createReply(tc.body)
			reply.Status, reply.Err = tc.status, tc.transportErr
			client := spriteRoutes(t, reply)
			_, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: "sprite-1"})
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			assert.ErrorContains(t, err, tc.message)
			assert.NotContains(t, err.Error(), "private response")
			assert.Equal(t, tc.requestID, failure.RequestID)
			assert.Equal(t, tc.outcome, failure.Outcome)
		})
	}
}

func TestCreateRequiresName(t *testing.T) {
	_, err := spriteRoutes(t).Create(t.Context(), sandbox.CreateOptions{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestStatusAndDelete(t *testing.T) {
	client := spriteRoutes(t, lookupReply("replacement"), lookupReply("sprite-1"),
		conformance.Exchange{Request: "DELETE /v1/sprites/sprite-1", Status: http.StatusNoContent}, lookupReply("replacement"))
	_, err := client.Status(t.Context(), testRef())
	assert.ErrorIs(t, err, sandbox.ErrStale)
	require.NoError(t, client.Delete(t.Context(), testRef()))
	assert.ErrorIs(t, client.Delete(t.Context(), testRef()), sandbox.ErrStale)
}

func TestExecHTTP(t *testing.T) {
	t.Run("frames", func(t *testing.T) {
		const body = "\x01out\n\x02err\n\x03\x07"
		client := spriteRoutes(t, lookupReply("sprite-1"), conformance.Exchange{
			Request:  "POST /v1/sprites/sprite-1/exec?cmd=sh&cmd=-c&cmd=echo+out&dir=%2Fwork&env=A%3Dfirst&env=Z%3Dlast&path=sh&stdin=false",
			Response: body,
		})
		var stdout, stderr bytes.Buffer
		command := sandbox.Command{Argv: []string{"sh", "-c", "echo out"}, Dir: "/work", Env: map[string]string{"Z": "last", "A": "first"}}
		result, err := client.ExecHTTPStream(t.Context(), testRef(), command, &stdout, &stderr)
		require.NoError(t, err)
		require.Equal(t, new(7), result.ExitCode)
		assert.Equal(t, "out\n", stdout.String())
		assert.Equal(t, "err\n", stderr.String())
	})
	client := spriteRoutes(t, lookupReply("sprite-1"), conformance.Exchange{
		Request: "POST /v1/sprites/sprite-1/exec?cmd=echo&path=echo&stdin=false", Response: "\x01partial",
	})
	var stdout bytes.Buffer
	result, err := client.ExecHTTPStream(t.Context(), testRef(), sandbox.Command{Argv: []string{"echo"}}, &stdout, nil)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Nil(t, result.ExitCode)
	assert.Equal(t, "partial", stdout.String())
}

func TestFilesBinary(t *testing.T) {
	payload := []byte{0xff, 0, 0xfe}
	client := spriteRoutes(t,
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/fs/read?path=%2Ftmp%2Fblob", Response: "\x00\xff\x01"},
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "PUT /v1/sprites/sprite-1/fs/write?path=%2Ftmp%2Fblob", Response: `{"path":"/tmp/blob","size":3}`, Check: func(req *http.Request) {
			got, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, payload, got)
		}},
	)
	assert.Equal(t, []byte{0, 0xff, 1}, conformance.ReadContents(t, t.Context(), client.ReadFile, testRef(), "/tmp/blob"))
	require.NoError(t, client.WriteFile(t.Context(), testRef(), "/tmp/blob", bytes.NewReader(payload)))
}

func TestCheckpointRestore(t *testing.T) {
	client := spriteRoutes(t, lookupReply("sprite-1"), conformance.Exchange{
		Request: "POST /v1/sprites/sprite-1/checkpoints/v7/restore",
		Response: `{"time":"2026-01-05T10:30:00Z","type":"info","data":"rewinding"}
{"time":"2026-01-05T10:30:01Z","type":"complete","data":"v7"}
`,
	})
	events, err := client.RestoreCheckpoint(t.Context(), testRef(), "v7")
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, "complete", events[1].Type)
}

func TestConstructor(t *testing.T) {
	transport := spriteTransport(t)
	caller := &http.Client{Transport: transport}
	_, err := New(Config{Token: "secret", Endpoint: "https://api.sprites.dev", HTTPClient: caller})
	require.NoError(t, err)
	assert.Nil(t, caller.CheckRedirect, "New mutated caller CheckRedirect")

	client, err := New(Config{Token: "secret"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.sprites.dev", client.endpoint)
	dialer, ok := client.wsDialer.(*websocket.Dialer)
	require.True(t, ok)
	assert.Equal(t, defaultTimeout, dialer.HandshakeTimeout)
}

func TestLive(t *testing.T) {
	client := liveClient(t)
	conformance.Live(t, client, func() sandbox.CreateOptions {
		name, err := NewName("enclave-live")
		require.NoError(t, err)
		return sandbox.CreateOptions{RequestID: name}
	})
}

func TestLiveProcess(t *testing.T) {
	client := liveClient(t)
	name, err := NewName("enclave-process")
	require.NoError(t, err)
	ref, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: name})
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	conformance.Process(t, client, ref)
}

func TestLiveProcessAttachment(t *testing.T) {
	client := liveClient(t)
	name, err := NewName("enclave-process-attach")
	require.NoError(t, err)
	ref, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: name})
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p, err := client.OpenProcess(ctx, ref, sandbox.Command{Argv: []string{"cat"}})
	require.NoError(t, err)
	defer p.Close()
	go io.Copy(io.Discard, p.Stderr())
	_, err = io.WriteString(p.Stdin(), "first\n")
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout()).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "first\n", line)
	command := p.(sandbox.ReferencedProcess).Ref()
	if command.ID == "" {
		t.Skip("provider did not emit a raw process identity on this API version")
	}
	require.NoError(t, p.Close())
	attached, err := client.AttachProcess(ctx, command)
	require.NoError(t, err)
	defer attached.Close()
	go io.Copy(io.Discard, attached.Stderr())
	_, err = io.WriteString(attached.Stdin(), "second\n")
	require.NoError(t, err)
	require.NoError(t, attached.Stdin().Close())
	data, err := io.ReadAll(attached.Stdout())
	require.NoError(t, err)
	require.Contains(t, string(data), "second\n")
	result, err := attached.Wait()
	require.NoError(t, err)
	require.Equal(t, new(0), result.ExitCode)
}

// Each name-routed operation must first verify the immutable Sprite identity.
func verifiedRoutes(t *testing.T, requests ...conformance.Exchange) *Client {
	t.Helper()
	exchanges := make([]conformance.Exchange, 0, 2*len(requests))
	for _, exchange := range requests {
		exchanges = append(exchanges, lookupReply(testRef().ID), exchange)
	}
	return spriteRoutes(t, exchanges...)
}

func TestNames(t *testing.T) {
	_, err := New(Config{Endpoint: "http://untrusted.invalid"})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	dialer := &websocket.Dialer{HandshakeTimeout: time.Second}
	c, err := New(Config{WebSocketDialer: dialer})
	require.NoError(t, err)
	assert.NotSame(t, dialer, c.wsDialer)
	name, err := NewName("")
	require.NoError(t, err)
	assert.Regexp(t, "^enclave-[a-f0-9]{16}$", name)
	_, err = NewName("/bad")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)

	for name, tc := range map[string]struct {
		body string
		kind error
	}{
		"missing id":   {`{"name":"sprite-1"}`, sandbox.ErrUnknown},
		"missing name": {`{"id":"s1"}`, sandbox.ErrUnknown},
		"wrong name":   {`{"id":"s1","name":"changed"}`, sandbox.ErrConflict},
	} {
		t.Run(name, func(t *testing.T) {
			c := spriteRoutes(t, createReply(tc.body), conformance.Exchange{Request: lookupReply("").Request, Response: tc.body})
			_, err := c.Create(t.Context(), sandbox.CreateOptions{RequestID: testRef().Name})
			assert.ErrorIs(t, err, tc.kind)
			ref, err := c.ResolveName(t.Context(), testRef().Name)
			assert.ErrorIs(t, err, sandbox.ErrStale)
			assert.Equal(t, testRef().Name, ref.Name)
		})
	}
	c = spriteRoutes(t, conformance.Exchange{Request: lookupReply("").Request, Status: 404})
	_, err = c.ResolveName(t.Context(), "..")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.ResolveName(t.Context(), testRef().Name)
	assert.ErrorIs(t, err, sandbox.ErrNotFound)
	_, _, err = c.GetURL(t.Context(), sandbox.SandboxRef{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.Status(t.Context(), sandbox.SandboxRef{ID: "id", Provider: provider, Name: ".."})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestHTTPExit(t *testing.T) {
	errReader := iotest.ErrReader(io.ErrClosedPipe)
	for name, tc := range map[string]struct {
		reader io.Reader
		header string
		code   *int
		want   error
	}{
		"exit header": {strings.NewReader("abc"), "8", new(8), nil},
		"exit tag":    {strings.NewReader("\x03"), "", new(0), nil},
		"body read":   {errReader, "", nil, io.ErrClosedPipe},
		"exit read":   {io.MultiReader(strings.NewReader("\x03"), errReader), "", nil, io.ErrClosedPipe},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := decodeExec(tc.reader, io.Discard, io.Discard, tc.header)
			assert.Equal(t, tc.code, result.ExitCode)
			assert.ErrorIs(t, err, tc.want)
		})
	}
	r, w := io.Pipe()
	require.NoError(t, r.Close())
	_, err := decodeExec(strings.NewReader("x"), w, nil, "")
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	assert.NoError(t, w.Close())
}

func TestProgress(t *testing.T) {
	ctx, ref := t.Context(), testRef()
	c := verifiedRoutes(t,
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/checkpoints", Response: `[{"id":"v1"}]`},
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/checkpoints/v1", Response: `{"id":"v1"}`},
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/checkpoint", JSON: `{"comment":"before"}`, Response: `{"type":"complete"}`},
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/exec/s1/kill?signal=TERM", Response: `{"type":"complete"}`})
	checkpoints, err := c.ListCheckpoints(ctx, ref, CheckpointListOptions{})
	require.NoError(t, err)
	assert.Equal(t, []Checkpoint{{ID: "v1"}}, checkpoints)
	checkpoint, err := c.GetCheckpoint(ctx, ref, "v1")
	require.NoError(t, err)
	assert.Equal(t, Checkpoint{ID: "v1"}, checkpoint)
	_, err = c.CreateCheckpoint(ctx, ref, "before")
	require.NoError(t, err)
	_, err = c.KillSession(ctx, ref, "s1", "TERM")
	require.NoError(t, err)
	_, err = c.RestoreCheckpoint(ctx, ref, "..")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	for name, body := range map[string]string{
		"invalid": "{", "incomplete": `{"type":"info"}`, "failure": `{"type":"error","error":"failed"}`,
	} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{Body: io.NopCloser(strings.NewReader(body))}
			_, err := readProgress(resp)
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
		})
	}
}

func TestSessions(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		kind error
	}{
		"no list":        {"{", sandbox.ErrUnknown},
		"provider error": {`{"error":"failure"}`, sandbox.ErrTemporary},
		"active":         {`{"sessions":[{"id":"s1"}]}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := verifiedRoutes(t, conformance.Exchange{Request: "GET /v1/sprites/sprite-1/exec", Response: tc.body})
			sessions, err := c.ListSessions(t.Context(), testRef())
			assert.ErrorIs(t, err, tc.kind)
			if tc.kind == nil {
				assert.Equal(t, []Session{{ID: "s1"}}, sessions)
			}
		})
	}
}

func TestLookupFailures(t *testing.T) {
	for status, kind := range map[int]error{422: sandbox.ErrInvalid, 501: sandbox.ErrUnsupported} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c := spriteRoutes(t, conformance.Exchange{Request: lookupReply("").Request, Status: status})
			_, err := c.Status(t.Context(), testRef())
			assert.ErrorIs(t, err, kind)
		})
	}
}

func TestPartialLists(t *testing.T) {
	ctx, ref := t.Context(), testRef()
	c := verifiedRoutes(t,
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/checkpoints", Response: `[{"id":"a"},42]`},
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/services", Response: `[{"name":"a"},42]`})
	checkpoints, err := c.ListCheckpoints(ctx, ref, CheckpointListOptions{})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Nil(t, checkpoints)
	services, err := c.ListServices(ctx, ref)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Nil(t, services)
}
