package upstash

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	demo "github.com/kelindar/enclave/internal/demoenv"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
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
	result, err := client.execBuffered(t.Context(), ref(), sandbox.Command{Argv: []string{"printf", "x"}})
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
			result, err := client.execCombinedStream(t.Context(), ref(), sandbox.Command{Argv: []string{"echo", "hello"}}, &output)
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

// Only the native HTTP protocol tests use these endpoints. SDK execution uses WebSockets.
const (
	exitMarker   = "event: exit\n"
	errorMarker  = "event: error\n"
	maxMarker    = len(errorMarker)
	maxEventSize = 256 << 10
)

func (c *Client) execBuffered(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	target := execHTTPRoute(ref, cmd, "exec upstash box").Append("/exec")
	data, err := boxValue[execResponse](c, ctx, http.MethodPost, target, execHTTPBody(cmd))
	if err != nil {
		return sandbox.Result{}, err
	}
	var output execwire.CapturedOutput
	if _, err := output.Stdout.Write([]byte(data.Output)); err != nil {
		return sandbox.Result{}, err
	}
	if _, err := output.Stderr.Write([]byte(data.Error)); err != nil {
		return sandbox.Result{}, err
	}
	result := output.Result(sandbox.Result{ExitCode: data.ExitCode})
	if data.ExitCode == nil {
		return result, &sandbox.Error{Op: "exec upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return result, nil
}
func (c *Client) execCombinedStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout io.Writer) (sandbox.Result, error) {
	const op = "stream upstash box"
	target := execHTTPRoute(ref, cmd, op).Append("/exec-stream")
	resp, err := c.requestJSON(ctx, http.MethodPost, target, execHTTPBody(cmd), op)
	if err != nil {
		return sandbox.Result{}, err
	}

	var capture execwire.CapturedOutput
	var output io.Writer = &capture.Stdout
	if stdout != nil {
		output = io.MultiWriter(stdout, output)
	}
	exit, err := consumeStream(resp.Body, output)
	return capture.Result(sandbox.Result{ExitCode: exit}), errors.Join(err, resp.Body.Close())
}
func execHTTPRoute(ref sandbox.SandboxRef, cmd sandbox.Command, op string) route {
	return boxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Check(unsupportedIf(len(cmd.Env) != 0, op))
}
func execHTTPBody(cmd sandbox.Command) any {
	return struct {
		Command []string `json:"command"`
		Folder  string   `json:"folder,omitempty"`
	}{cmd.Argv, cmd.Dir}
}

type execResponse struct {
	ExitCode *int   `json:"exit_code"`
	Output   string `json:"output"`
	Error    string `json:"error"`
}

func consumeStream(body io.Reader, dst io.Writer) (*int, error) {
	var pending []byte
	buf := make([]byte, 32<<10)
	for {
		n, readErr := body.Read(buf)
		pending = append(pending, buf[:n]...)
		pos, marker := streamMarker(pending)
		end := pos
		if end < 0 {
			end = max(0, len(pending)-maxMarker+1)
		}
		if err := execwire.Write(dst, pending[:end]); err != nil {
			return nil, streamFailure(err)
		}
		pending = pending[end:]
		if data, ok := eventData(pending, marker); ok {
			return decodeStreamEvent(marker, data)
		}
		if pos >= 0 && len(pending) > maxEventSize {
			return nil, streamFailure(errors.New("oversized Upstash command event"))
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			readErr = execwire.Write(dst, pending)
		}
		return nil, streamFailure(readErr)
	}
}

func eventData(payload []byte, marker string) ([]byte, bool) {
	if marker == "" {
		return nil, false
	}
	payload = payload[len(marker):]
	line, _, ok := bytes.Cut(payload, []byte("\n"))
	if !ok || len(line) > maxEventSize {
		return nil, false
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	return bytes.TrimSpace(data), ok
}

func decodeStreamEvent(marker string, data []byte) (*int, error) {
	if marker == errorMarker {
		return nil, &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrTemporary, Outcome: sandbox.Confirmed, Cause: errors.New(string(data))}
	}
	var exit struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal(data, &exit); err != nil || exit.ExitCode == nil {
		return nil, streamFailure(err)
	}
	return exit.ExitCode, nil
}

func streamFailure(cause error) error {
	return &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: cause}
}

func streamMarker(pending []byte) (int, string) {
	exit := bytes.Index(pending, []byte(exitMarker))
	err := bytes.Index(pending, []byte(errorMarker))
	if err >= 0 && (exit < 0 || err < exit) {
		return err, errorMarker
	}
	if exit < 0 {
		return -1, ""
	}
	return exit, exitMarker
}

func Example_upstash_httpExecution() {
	ctx, c, ref := upstashExample()
	cmd := sandbox.Command{Argv: []string{"printf", "hello"}}
	demo.ValueOrExit(c.execBuffered(ctx, ref, cmd))
	demo.ValueOrExit(c.execCombinedStream(ctx, ref, cmd, io.Discard))
}

func TestSnapshotPoll(t *testing.T) {
	const create = "POST /v2/box/box_1/snapshots"
	const list = "GET /v2/box/box_1/snapshots"
	const pending = `{"id":"snap","status":"creating"}`
	for name, tc := range map[string]struct {
		first  string
		poll   []conformance.Exchange
		status string
		want   error
	}{
		"ready":            {pending, []conformance.Exchange{{Request: list, Response: `{"snapshots":[{"id":"other"}]}`}, {Request: list, Response: `{"snapshots":[{"id":"snap","status":"ready"}]}`}}, "ready", nil},
		"provider failure": {`{"id":"snap","status":"error"}`, nil, "error", sandbox.ErrState},
		"poll failure":     {pending, []conformance.Exchange{{Request: list, Err: io.ErrUnexpectedEOF}}, "creating", sandbox.ErrTemporary},
		"poll deadline":    {pending, nil, "creating", sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			initial := conformance.Exchange{Request: create, JSON: `{"name":"before"}`, Response: tc.first}
			c := boxRoutes(t, append([]conformance.Exchange{initial}, tc.poll...)...)
			c.createTimeout = time.Second
			if errors.Is(tc.want, sandbox.ErrUnknown) {
				c.createTimeout = -1
			}
			snapshot, err := c.CreateSnapshot(t.Context(), ref(), "before")
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, Snapshot{ID: "snap", Status: tc.status}, snapshot)
		})
	}
	c := boxRoutes(t, conformance.Exchange{Request: "DELETE /v2/box/box_1/snapshots/snap"})
	assert.NoError(t, c.DeleteSnapshot(t.Context(), ref(), "snap"))
	for _, invalid := range []string{" ", "nul\x00"} {
		_, err := c.CreateSnapshot(t.Context(), ref(), invalid)
		assert.ErrorIs(t, err, sandbox.ErrInvalid)
		assert.ErrorIs(t, c.DeleteSnapshot(t.Context(), ref(), invalid), sandbox.ErrInvalid)
		_, err = c.CreateFromSnapshot(t.Context(), invalid, RestoreOptions{})
		assert.ErrorIs(t, err, sandbox.ErrInvalid)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c = boxRoutes(t, conformance.Exchange{Request: create, Response: pending, Check: func(*http.Request) { cancel() }})
	c.createTimeout = time.Second
	c.pollInterval = time.Hour
	result, err := c.CreateSnapshot(ctx, ref(), "cancelled")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "snap", result.ID)
}

func TestCreateOutcomes(t *testing.T) {
	for name, tc := range map[string]struct {
		status   int
		response string
		kind     error
		id       string
	}{
		"lost identity":       {200, "{}", sandbox.ErrUnknown, ""},
		"provisioning failed": {200, `{"id":"failed","status":"error"}`, sandbox.ErrState, "failed"},
		"poll deadline":       {408, "late", sandbox.ErrUnknown, ""},
		"unavailable":         {503, "offline", sandbox.ErrUnknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := boxRoutes(t, conformance.Exchange{Request: "POST /v2/box", Status: tc.status, Response: tc.response})
			box, err := c.Create(t.Context(), sandbox.CreateOptions{})
			assert.ErrorIs(t, err, tc.kind)
			assert.Equal(t, tc.id, box.ID)
		})
	}
	c := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box/box_1/status", Status: 408})
	_, err := c.Status(t.Context(), ref())
	assert.ErrorIs(t, err, sandbox.ErrTemporary)
	assert.NotErrorIs(t, err, sandbox.ErrUnknown)
}

func TestEmptyRejection(t *testing.T) {
	err := responseError("read", &http.Response{StatusCode: http.StatusUnauthorized}, false)
	assert.ErrorIs(t, err, sandbox.ErrAuth)
	var failure *sandbox.Error
	require.ErrorAs(t, err, &failure)
	assert.ErrorContains(t, failure.Cause, "status 401")
}
