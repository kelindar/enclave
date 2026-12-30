package sprites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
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
