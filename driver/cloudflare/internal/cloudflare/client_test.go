package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bridgeFixture(t *testing.T, replies ...conformance.Exchange) *Client {
	t.Helper()
	client, err := New(Config{Endpoint: "https://bridge.example", HTTPClient: &http.Client{Transport: conformance.HTTP(t, nil, replies...)}})
	require.NoError(t, err)
	return client
}

const standardOutput = "stdout"
const createDemo = "PUT /v1/sandboxes/demo"

var (
	capabilitiesReply = conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":1}`}
	demoRef           = sandbox.SandboxRef{Provider: provider, ID: "demo"}
)

func TestBridge(t *testing.T) {
	client := bridgeFixture(t,
		conformance.Exchange{Request: "GET /v1/sandboxes/demo", Response: `{"state":"stopped","native":"stopped"}`},
		capabilitiesReply,
		conformance.Exchange{Request: "POST /v1/sandboxes/demo/exec", Response: "{\"type\":\"stdout\",\"data\":\"AP8=\"}\n"},
	)
	status, err := client.Status(t.Context(), demoRef)
	require.NoError(t, err)
	assert.Equal(t, sandbox.Stopped, status.State)
	result, err := client.Exec(t.Context(), demoRef, sandbox.Command{Argv: []string{"echo", "ignored"}})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Nil(t, result.ExitCode)
	assert.Equal(t, []byte{0, 0xff}, result.Stdout)
}

func TestIdleTimeout(t *testing.T) {
	opts := sandbox.CreateOptions{RequestID: demoRef.ID}
	create := conformance.Exchange{Request: createDemo, JSON: "{}"}
	caps := conformance.Exchange{Request: capabilitiesReply.Request, Response: `{"version":1,"operations":["inactivity"]}`}
	set := conformance.Exchange{Request: "POST /v1/sandboxes/demo/inactivity", JSON: `{"timeout_ms":1200000}`}
	ctx := t.Context()
	ref, err := bridgeFixture(t, caps, create, set).CreateWithIdleTimeout(ctx, opts, 20*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, demoRef, ref)

	set.Status = http.StatusServiceUnavailable
	ref, err = bridgeFixture(t, caps, create, set).CreateWithIdleTimeout(ctx, opts, 20*time.Minute)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Equal(t, demoRef, ref)

	ref, err = bridgeFixture(t, capabilitiesReply, create).CreateWithIdleTimeout(ctx, opts, time.Minute)
	assert.NoError(t, err)
	assert.Equal(t, demoRef, ref)
	_, err = bridgeFixture(t).CreateWithIdleTimeout(ctx, opts, time.Nanosecond)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestLostCreate(t *testing.T) {
	client := bridgeFixture(t, capabilitiesReply,
		conformance.Exchange{Request: "PUT /v1/sandboxes/recoverable", Err: io.ErrUnexpectedEOF},
	)
	ref, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: "recoverable"})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Equal(t, "recoverable", ref.ID)
}

func TestOutboundHeaders(t *testing.T) {
	caps := conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":1,"operations":["outbound_headers"]}`}
	client := bridgeFixture(t, caps, conformance.Exchange{Request: createDemo, JSON: `{"headers":{"example.com":{"Authorization":"Bearer token"}}}`}, caps, conformance.Exchange{Request: "PUT /v1/sandboxes/demo/headers", JSON: `{"headers":{"example.com":{"Authorization":"Bearer replacement"}}}`}, caps, conformance.Exchange{Request: "PUT /v1/sandboxes/demo/headers", JSON: `{"headers":{}}`})
	ref, err := client.CreateWithHeaders(t.Context(), sandbox.CreateOptions{RequestID: "demo"}, map[string]map[string]string{"example.com": {"Authorization": "Bearer token"}})
	require.NoError(t, err)
	require.NoError(t, client.UpdateHeaders(t.Context(), ref, map[string]map[string]string{"example.com": {"Authorization": "Bearer replacement"}}))
	require.NoError(t, client.UpdateHeaders(t.Context(), ref, map[string]map[string]string{}))
	client = bridgeFixture(t, capabilitiesReply)
	_, err = client.CreateWithHeaders(t.Context(), sandbox.CreateOptions{RequestID: "demo"}, map[string]map[string]string{"example.com": {"Authorization": "Bearer token"}})
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
	assert.ErrorIs(t, bridgeFixture(t, capabilitiesReply).UpdateHeaders(t.Context(), ref, nil), sandbox.ErrUnsupported)
}

type failedWriter struct{ err error }

func (w failedWriter) Write([]byte) (int, error) { return 0, w.err }

func TestPreviewDiscovery(t *testing.T) {
	capabilities := conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":1,"operations":["previews"]}`}
	client := bridgeFixture(t, capabilities,
		conformance.Exchange{Request: "GET /v1/sandboxes/demo/preview?port=8080", Response: `{"url":"https://bridge.example/previews/demo/"}`},
		capabilities,
		conformance.Exchange{Request: "GET /v1/sandboxes/demo/preview?port=9000", Response: `{"url":"https://bridge.example/previews/demo/?token=private"}`},
	)
	address, err := client.PreviewURL(t.Context(), demoRef, 8080)
	require.NoError(t, err)
	assert.Equal(t, "https://bridge.example/previews/demo/", address.String())
	_, err = client.PreviewURL(t.Context(), demoRef, 9000)
	assert.ErrorIs(t, err, sandbox.ErrTemporary)
	_, err = client.PreviewURL(t.Context(), demoRef, 0)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestExecOutput(t *testing.T) {
	var body bytes.Buffer
	enc, exit := json.NewEncoder(&body), 7
	for range 17 {
		require.NoError(t, enc.Encode(execEvent{Type: standardOutput, Data: make([]byte, 64<<10)}))
	}
	require.NoError(t, enc.Encode(execEvent{Type: "stderr", Data: []byte("error output")}))
	require.NoError(t, enc.Encode(execEvent{Type: "exit", Result: sandbox.Result{ExitCode: &exit, StderrTruncated: true}}))
	reply := conformance.Exchange{Request: "POST /v1/sandboxes/demo/exec", Response: body.String()}
	cmd := sandbox.Command{Argv: []string{"test"}}

	t.Run("known exit despite truncation", func(t *testing.T) {
		client := bridgeFixture(t, capabilitiesReply, reply)
		result, err := client.Exec(t.Context(), demoRef, cmd)
		require.NoError(t, err)
		require.Equal(t, new(7), result.ExitCode)
		assert.Len(t, result.Stdout, 1<<20)
		assert.Equal(t, "error output", string(result.Stderr))
		assert.True(t, result.StdoutTruncated)
		assert.True(t, result.StderrTruncated)
	})

	t.Run("writer failure before exit", func(t *testing.T) {
		client := bridgeFixture(t, capabilitiesReply, reply)
		sinkErr := errors.New("sink closed")
		result, err := client.ExecStream(t.Context(), demoRef, cmd, failedWriter{sinkErr}, io.Discard)
		assert.ErrorIs(t, err, sinkErr)
		assert.ErrorIs(t, err, sandbox.ErrUnknown)
		assert.Nil(t, result.ExitCode)
	})
}

func TestLiveBridge(t *testing.T) {
	config := liveConfig(t)
	client, err := New(config)
	require.NoError(t, err)
	conformance.Live(t, client, conformance.RecoveryOptions)
}

func TestLiveProcess(t *testing.T) {
	client, err := New(liveConfig(t))
	require.NoError(t, err)
	ref, err := client.Create(t.Context(), conformance.RecoveryOptions())
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	status, err := client.Status(t.Context(), ref)
	require.NoError(t, err)
	if status.State == sandbox.Pending {
		conformance.WaitRunning(t, t.Context(), client, ref)
	}
	conformance.Process(t, client, ref)
}

func TestLiveLifecycle(t *testing.T) {
	config := liveConfig(t)
	original := http.DefaultTransport
	var lost atomic.Bool
	config.HTTPClient = &http.Client{Transport: conformance.Transport(func(req *http.Request) (*http.Response, error) {
		response, err := original.RoundTrip(req)
		if err == nil && req.Method == http.MethodPut && response.StatusCode >= 200 && response.StatusCode < 300 && lost.CompareAndSwap(false, true) {
			response.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return response, err
	})}
	client, err := New(config)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	opts := conformance.RecoveryOptions()
	ref, err := client.Create(ctx, opts)
	conformance.CleanupSandbox(t, client, ref)
	require.ErrorIs(t, err, sandbox.ErrUnknown)
	require.Equal(t, opts.RequestID, ref.ID)
	conformance.WaitRunning(t, ctx, client, ref)
	sinkErr := errors.New("conformance sink disconnected")
	result, err := client.ExecStream(ctx, ref, sandbox.Command{Argv: []string{"sh", "-c", "printf started; exec sleep 15"}}, failedWriter{sinkErr}, io.Discard)
	assert.ErrorIs(t, err, sinkErr)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.Nil(t, result.ExitCode)
	require.NoError(t, client.Stop(ctx, ref))
	status, err := client.Status(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, sandbox.Stopped, status.State)
	_, err = client.Exec(ctx, ref, sandbox.Command{Argv: []string{"true"}})
	assert.ErrorIs(t, err, sandbox.ErrState)
	assert.ErrorIs(t, client.ReadFile(ctx, ref, "/etc/os-release", io.Discard), sandbox.ErrState)
	status, err = client.Status(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, sandbox.Stopped, status.State)
	require.NoError(t, client.Delete(ctx, ref))
	_, err = client.Create(ctx, opts)
	assert.ErrorIs(t, err, sandbox.ErrStale)
	_, err = client.Status(ctx, ref)
	assert.ErrorIs(t, err, sandbox.ErrNotFound)
}

func liveConfig(t *testing.T) Config {
	t.Helper()
	conformance.RequireLive(t, "ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
	endpoint, token := os.Getenv("ENCLAVE_CLOUDFLARE_URL"), os.Getenv("ENCLAVE_CLOUDFLARE_TOKEN")
	return Config{Endpoint: endpoint, Authenticate: func(r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}}
}

func TestUnavailableBridge(t *testing.T) {
	c := bridgeFixture(t, conformance.Exchange{Request: capabilitiesReply.Request, Err: io.ErrUnexpectedEOF},
		conformance.Exchange{Request: "GET /v1/sandboxes/demo", Status: 404})
	assert.ErrorIs(t, c.Delete(t.Context(), demoRef), io.ErrUnexpectedEOF)
	_, err := c.Status(t.Context(), demoRef)
	assert.ErrorIs(t, err, sandbox.ErrNotFound)
}
