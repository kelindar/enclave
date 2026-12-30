package upstash

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boxRoutes(t *testing.T, exchanges ...conformance.Exchange) *Client {
	t.Helper()
	transport := conformance.HTTP(t, http.Header{"X-Box-Api-Key": {"box_test_secret"}}, exchanges...)
	client, err := New(Config{
		APIKey: "box_test_secret", BaseURL: "https://box.test",
		HTTPClient: &http.Client{Transport: transport}, PollInterval: 1, CreateTimeout: 1, MaxFileBytes: 1024,
	})
	require.NoError(t, err)
	return client
}

func ref() sandbox.SandboxRef {
	return sandbox.SandboxRef{Provider: Provider, ID: "box_1", Name: "worker"}
}

func TestPendingCreate(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box", JSON: `{"runtime":"golang","keep_alive":true}`, Response: `{"id":"box_1","name":"worker","status":"creating"}`})

	got, err := client.CreateWithOptions(t.Context(), CreateOptions{Runtime: "golang", KeepAlive: true})
	require.NoError(t, err)
	assert.Equal(t, ref(), got)
	lookup := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box/box_1/status", Response: `{"status":"paused"}`})
	status, err := lookup.Status(t.Context(), got)
	require.NoError(t, err)
	assert.Equal(t, sandbox.Status{State: sandbox.Paused, Native: "paused"}, status)
}

func TestCreateRequestID(t *testing.T) {
	client := boxRoutes(t)
	_, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: "recover-me"})
	assert.ErrorIs(t, err, sandbox.ErrUnsupported)
}

func TestAttachedHeaders(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box", JSON: `{"attach_headers":{"example.com":{"Authorization":"Bearer test-token"}}}`, Response: `{"id":"box_1","name":"worker","status":"running"}`})
	got, err := client.CreateWithHeaders(t.Context(), sandbox.CreateOptions{}, map[string]map[string]string{"example.com": {"Authorization": "Bearer test-token"}})
	require.NoError(t, err)
	require.Equal(t, ref(), got)
}

func TestExecResult(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box/box_1/exec", JSON: `{"command":["printf","x"]}`, Response: `{"exit_code":7,"output":"out","error":"err"}`})
	result, err := client.ExecBuffered(t.Context(), ref(), sandbox.Command{Argv: []string{"printf", "x"}})
	require.NoError(t, err)
	require.Equal(t, sandbox.Result{ExitCode: new(7), Stdout: []byte("out"), Stderr: []byte("err")}, result)
}

func TestBinaryFiles(t *testing.T) {
	want := []byte{0x00, 0xff, 0xc3, 0x28, 0x7f}
	encoded := base64.StdEncoding.EncodeToString(want)
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/files/write", JSON: `{"path":"/workspace/home/blob","encoding":"base64","content":"` + encoded + `"}`, Status: http.StatusNoContent},
		conformance.Exchange{Request: "GET /v2/box/box_1/files/read?encoding=base64&path=%2Fworkspace%2Fhome%2Fblob", Response: `{"content":"` + encoded + `"}`},
	)
	require.NoError(t, client.WriteBase64File(t.Context(), ref(), "blob", iotest.OneByteReader(bytes.NewReader(want))))

	assert.Equal(t, want, conformance.ReadContents(t, t.Context(), client.ReadBase64File, ref(), "blob"))
}

func TestNilWriter(t *testing.T) {
	client := boxRoutes(t)
	err := client.ReadFile(t.Context(), ref(), "blob", nil)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestCombinedStream(t *testing.T) {
	tests := []struct {
		name, output string
		body         io.Reader
		code         *int
		wantErr      error
	}{
		{name: "split exit", output: "hello\n", body: io.MultiReader(strings.NewReader("hello\nevent: ex"), strings.NewReader("it\ndata: {\"exit_code\":3}\n\n")), code: new(3)},
		{name: "oversized event", output: "hello", body: strings.NewReader("hello" + exitMarker + "data:" + strings.Repeat("0", 1<<19)), wantErr: sandbox.ErrUnknown},
		{name: "missing exit", output: "partial output", body: strings.NewReader("partial output"), wantErr: sandbox.ErrUnknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box/box_1/exec-stream", ResponseBody: test.body})
			var output bytes.Buffer
			result, err := client.ExecCombinedStream(t.Context(), ref(), sandbox.Command{Argv: []string{"echo", "hello"}}, &output, nil)
			assert.ErrorIs(t, err, test.wantErr)
			assert.Equal(t, test.output, output.String())
			assert.Equal(t, test.code, result.ExitCode)
		})
	}
}

func TestRestorePolicy(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{
		Request: "POST /v2/box/from-snapshot", JSON: `{"snapshot_id":"snap_1","network_policy":{"mode":"deny-all"}}`,
		Response: `{"id":"box_2","status":"creating"}`,
	})
	got, err := client.CreateFromSnapshot(t.Context(), "snap_1", RestoreOptions{NetworkPolicy: &NetworkPolicy{Mode: "deny-all"}})
	require.NoError(t, err)
	assert.Equal(t, "box_2", got.ID)
}

func TestDeleteAbsent(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{Request: "DELETE /v2/box/box_1", Status: http.StatusNotFound, Response: `{"error":"missing"}`})
	assert.NoError(t, client.Delete(t.Context(), ref()))
}

func TestInvalidConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want error
	}{
		{name: "HTTP endpoint", cfg: Config{BaseURL: "http://box.test", APIKey: "k"}, want: sandbox.ErrInvalid},
		{name: "missing key", cfg: Config{BaseURL: "https://box.test"}, want: sandbox.ErrAuth},
		{name: "userinfo", cfg: Config{BaseURL: "https://user:pass@box.test", APIKey: "k"}, want: sandbox.ErrInvalid},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := New(test.cfg)
			assert.ErrorIs(t, err, test.want)
		})
	}
}

func TestCreateDenied(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		plan       bool
	}{
		{"paid plan", `{"error":"Creating new Boxes requires a paid plan. You can still use your existing Boxes."}`, true},
		{"private details", `{"error":"private-token"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box", Status: http.StatusForbidden, Response: tc.body})
			_, err := client.Create(t.Context(), sandbox.CreateOptions{})
			require.ErrorIs(t, err, sandbox.ErrAuth)
			assert.Equal(t, tc.plan, strings.Contains(err.Error(), "paid plan"))
			assert.NotContains(t, err.Error(), "private-token")
		})
	}
}
