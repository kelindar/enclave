package munito

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testRoutes(t *testing.T, exchanges ...conformance.Exchange) *Client {
	t.Helper()
	prefix := "/sandboxes/v1"
	for i, exchange := range exchanges {
		method, path, _ := strings.Cut(exchange.Request, " ")
		exchanges[i].Request = method + " " + prefix + path
	}
	transport := conformance.HTTP(t, http.Header{"Authorization": {"Bearer test-key"}}, exchanges...)
	client, err := New(Config{APIKey: "test-key", Endpoint: "https://munito.test/sandboxes/v1", HTTPClient: &http.Client{Transport: transport}})
	require.NoError(t, err)
	return client
}

func testValue[T any](t *testing.T, call func() (T, error)) T {
	t.Helper()
	value, err := call()
	require.NoError(t, err)
	return value
}

func liveClient(t *testing.T) *Client {
	t.Helper()
	conformance.RequireLive(t, "MUNITO_API_KEY")
	client, err := New(Config{APIKey: os.Getenv("MUNITO_API_KEY"), Endpoint: os.Getenv("MUNITO_ENDPOINT")})
	require.NoError(t, err)
	return client
}

func TestCreateRecovery(t *testing.T) {
	check := func(req *http.Request) {
		require.Equal(t, "persisted-key", req.Header.Get("Idempotency-Key"))
		require.Nil(t, req.GetBody)
	}
	client := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes", Err: io.ErrUnexpectedEOF, Check: check},
		conformance.Exchange{Request: "POST /sandboxes", Response: `{"id":"sbx_1","status":"pending"}`, Check: check},
	)
	opts := sandbox.CreateOptions{RequestID: "persisted-key"}
	_, err := client.Create(t.Context(), opts)
	require.ErrorIs(t, err, sandbox.ErrUnknown)
	ref, err := client.Create(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, "sbx_1", ref.ID)
}

func TestCreateCommand(t *testing.T) {
	for name, tc := range map[string]struct {
		opts CreateOptions
		body string
	}{
		"argv":  {CreateOptions{Command: []string{"echo", "a b"}, Persistent: new(false)}, `{"command":["echo","a b"],"persistent":false}`},
		"shell": {CreateOptions{Shell: "echo hello", TimeoutSeconds: 30}, `{"command":"echo hello","timeout":30}`},
		"empty": {CreateOptions{Command: []string{}}, `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			client := testRoutes(t, conformance.Exchange{Request: "POST /sandboxes", JSON: tc.body, Response: `{"id":"sbx_1"}`})
			_, err := client.CreateWithOptions(t.Context(), tc.opts)
			require.NoError(t, err)
		})
	}
	_, err := testRoutes(t).CreateWithOptions(t.Context(), CreateOptions{Command: []string{"echo"}, Shell: "echo"})
	require.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestCoreExecFiles(t *testing.T) {
	payload := []byte{0, 0xff, 1}
	client := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes", Status: http.StatusCreated, Response: `{"id":"sbx_1","status":"pending"}`, JSON: `{"template":"ubuntu"}`, Check: func(r *http.Request) {
			require.Equal(t, "request-1", r.Header.Get("Idempotency-Key"))
		}},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1", Response: `{"id":"sbx_1","status":"running"}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/exec", Response: "{\"type\":\"stdout\",\"data\":\"ok\"}\n{\"type\":\"exit\",\"exit_code\":0}\n",
			ResponseHeaders: http.Header{"Content-Type": {"application/x-ndjson"}},
			JSON:            `{"command":["printf","ok"],"cwd":"/workspace","env":{"ONE":"1"},"stream":true}`,
		},
		conformance.Exchange{Request: "PUT /sandboxes/sbx_1/files/content?path=%2Fworkspace%2Fbytes.bin", Response: `{}`, Check: func(r *http.Request) {
			data, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Equal(t, payload, data)
		}},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/files/content?path=%2Fworkspace%2Fbytes.bin", Response: string(payload)},
		conformance.Exchange{Request: "DELETE /sandboxes/sbx_1", Status: http.StatusNotFound, Response: `{"detail":"already deleted"}`},
	)

	ctx := context.Background()

	ref, err := client.CreateWithOptions(ctx, CreateOptions{
		RequestID: "request-1",
		Template:  "ubuntu",
	})
	require.NoError(t, err)
	require.Equal(t, sandbox.SandboxRef{Provider: Provider, ID: "sbx_1"}, ref)

	status, err := client.Status(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, sandbox.Status{State: sandbox.Running, Native: "running"}, status)

	result, err := client.Exec(ctx, ref, sandbox.Command{
		Argv: []string{"printf", "ok"},
		Dir:  "/workspace",
		Env:  map[string]string{"ONE": "1"},
	})
	require.NoError(t, err)
	require.Equal(t, sandbox.Result{ExitCode: new(0), Stdout: []byte("ok")}, result)

	require.NoError(t, client.WriteFile(ctx, ref, "/workspace/bytes.bin", bytes.NewReader(payload)))
	require.Equal(t, payload, conformance.ReadContents(t, ctx, client.ReadFile, ref, "/workspace/bytes.bin"))
	require.NoError(t, client.Delete(ctx, ref))

	t.Run("reference validation", func(t *testing.T) {
		client := testRoutes(t)
		_, err := client.Status(context.Background(), sandbox.SandboxRef{Provider: "other", ID: "sbx_1"})
		require.ErrorIs(t, err, sandbox.ErrInvalid)
	})
}

func TestExecStream(t *testing.T) {
	client := testRoutes(t, conformance.Exchange{
		Request: "POST /sandboxes/sbx_1/exec", ResponseHeaders: http.Header{"Content-Type": {"application/x-ndjson"}},
		Response: `{"type":"start"}
{"type":"stdout","data":"out\n"}
{"type":"stderr","data":"err\n"}
{"type":"truncated","stream":"stderr"}
{"type":"exit","exit_code":7}
`,
	})
	ref := sandbox.SandboxRef{Provider: Provider, ID: "sbx_1"}
	var stdout, stderr bytes.Buffer
	result, err := client.ExecStream(context.Background(), ref, sandbox.Command{Argv: []string{"run"}}, &stdout, &stderr)
	require.NoError(t, err)
	require.Equal(t, 7, *result.ExitCode)
	require.Equal(t, "out\n", stdout.String())
	require.Equal(t, "err\n", stderr.String())
	require.True(t, result.StderrTruncated)
}

func TestNativeCommands(t *testing.T) {
	client := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/pause", Response: `{"id":"sbx_1","status":"paused"}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/resume", JSON: `{"timeout":300}`, Response: `{"id":"sbx_1","status":"running"}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/fork", JSON: `{"count":2,"memory":false}`, Status: http.StatusCreated, Response: `{"data":[{"id":"sbx_2"},{"id":"sbx_3"}]}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/commands", Status: http.StatusCreated, Response: `{"id":"cmd_1","status":"running"}`},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/commands/cmd_1?stderr=2&stdout=4", Response: `{"id":"cmd_1","status":"exited","exit_code":3,"stdout":"more","stderr":"err"}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/commands/cmd_1/signal", JSON: `{"signal":15}`, Response: `{"id":"cmd_1","status":"exited","exit_code":143}`},
		conformance.Exchange{Request: "DELETE /sandboxes/sbx_1/commands/cmd_1", Status: http.StatusNotFound, Response: `{"detail":"command not found"}`},
	)

	ref := sandbox.SandboxRef{Provider: Provider, ID: "sbx_1"}
	ctx := context.Background()

	paused, err := client.Pause(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, ref, paused)
	resumed, err := client.Resume(ctx, ref, ResumeOptions{TimeoutSeconds: 300})
	require.NoError(t, err)
	require.Equal(t, ref, resumed)
	forks, err := client.Fork(ctx, ref, ForkOptions{Count: 2, Memory: new(false)})
	require.NoError(t, err)
	require.Equal(t, []sandbox.SandboxRef{
		{Provider: Provider, ID: "sbx_2"},
		{Provider: Provider, ID: "sbx_3"},
	}, forks)

	commandRef, err := client.StartCommand(ctx, ref, sandbox.Command{Argv: []string{"sleep", "1"}})
	require.NoError(t, err)
	require.Equal(t, "cmd_1", commandRef.ID)
	command, err := client.GetCommand(ctx, commandRef, 4, 2)
	require.NoError(t, err)
	require.Equal(t, "exited", command.Status)
	require.Equal(t, []byte("more"), command.Stdout)
	require.Equal(t, 3, *command.ExitCode)
	_, err = client.SignalCommand(ctx, commandRef, 15)
	require.NoError(t, err)
	require.NoError(t, client.DeleteCommand(ctx, commandRef))
}

// TestLive is intentionally opt-in. It requires a real Munito key and creates
// disposable sandboxes; ordinary unit test runs never contact the provider.
func TestLive(t *testing.T) {
	client := liveClient(t)
	conformance.Live(t, client, conformance.RecoveryOptions)
}

func TestLiveProcess(t *testing.T) {
	client := liveClient(t)
	ref, err := client.Create(t.Context(), conformance.RecoveryOptions())
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	conformance.Process(t, client, ref)
}

var fixtureRef = sandboxRef("demo")

func TestCreateValidation(t *testing.T) {
	_, err := New(Config{Endpoint: "https://name@host/"})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	gpu := &GPUOptions{Type: GPUTypeL4, Count: 1}
	for name, opts := range map[string]CreateOptions{
		"request": {RequestID: " "}, "cpu": {VCPUs: -1}, "memory": {MemoryMiB: -1}, "disk": {DiskGiB: -1}, "lifetime": {TimeoutSeconds: -1},
		"gpu model": {GPU: &GPUOptions{Count: 1}}, "gpu count": {GPU: &GPUOptions{Type: GPUTypeL4}},
		"template": {GPU: gpu, Template: "custom"}, "persistent": {GPU: gpu, Persistent: new(true)}, "network": {GPU: gpu, Networks: []string{"private"}},
	} {
		t.Run(name, func(t *testing.T) {
			want := sandbox.ErrInvalid
			if opts.GPU == gpu {
				want = sandbox.ErrUnsupported
			}
			_, err := testRoutes(t).CreateWithOptions(t.Context(), opts)
			assert.ErrorIs(t, err, want)
		})
	}
	_, err = (CreateOptions{GPU: gpu, Template: "base", Internet: new(false), Persistent: new(false)}).request()
	assert.NoError(t, err)
	c := testRoutes(t, conformance.Exchange{Request: "POST /sandboxes", Response: "{}"})
	_, err = c.Create(t.Context(), sandbox.CreateOptions{})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
}

func TestExecFailures(t *testing.T) {
	const request = "POST /sandboxes/demo/exec"
	cmd := sandbox.Command{Argv: []string{"ls"}}
	for name, tc := range map[string]struct{ frame, cause string }{
		"lost exit":    {`{"type":"stdout","base64":"YQ=="}`, "stream ended"},
		"missing code": {`{"type":"exit"}`, "no exit_code"},
		"corrupt":      {`{"type":"stdout","data":42}`, "event data"},
		"unknown":      {`{"type":"skip"}`, "unknown event"},
		"simple":       {`{"type":"error"}`, "command error"},
		"structured":   {`{"type":"error","error":{"detail":"failed"}}`, "failed"},
		"flat":         {`{"type":"error","error":"bad argv"}`, "bad argv"},
		"malformed":    {"{", "unexpected"},
	} {
		t.Run(name, func(t *testing.T) {
			c := testRoutes(t, conformance.Exchange{Request: request, Response: tc.frame})
			result, err := c.Exec(t.Context(), fixtureRef, cmd)
			assert.Nil(t, result.ExitCode)
			require.ErrorIs(t, err, sandbox.ErrUnknown)
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			assert.ErrorContains(t, failure.Cause, tc.cause)
			if name == "lost exit" {
				assert.Equal(t, "a", string(result.Stdout))
			}
		})
	}
	c := testRoutes(t, conformance.Exchange{Request: request, Response: `{"type":"stdout","data":"x"}`})
	r, w := io.Pipe()
	require.NoError(t, r.Close())
	_, err := c.ExecStream(t.Context(), fixtureRef, cmd, w, nil)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	assert.NoError(t, w.Close())
}

func TestCommandOutput(t *testing.T) {
	for name, body := range map[string]string{
		"invalid command": "1", "stdout": `{"stdout":1}`, "stderr": `{"stderr":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			var cmd BackgroundCommand
			assert.Error(t, cmd.UnmarshalJSON([]byte(body)))
		})
	}
	c := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes/demo/commands", Response: "{}"},
		conformance.Exchange{Request: "GET /sandboxes/demo/commands", Response: `[{"id":"1"}]`},
		conformance.Exchange{Request: "GET /sandboxes/demo/commands/1", Response: `{"stdout":[0,255],"stderr":null,"truncated":true}`})
	ctx := t.Context()
	_, err := c.StartCommand(ctx, fixtureRef, sandbox.Command{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.StartCommand(ctx, fixtureRef, sandbox.Command{Argv: []string{"ls"}})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	list, err := c.ListCommands(ctx, fixtureRef)
	require.NoError(t, err)
	require.Equal(t, []BackgroundCommand{{ID: "1"}}, list)
	out, err := c.GetCommand(ctx, sandbox.CommandRef{Sandbox: fixtureRef, ID: list[0].ID}, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, BackgroundCommand{Stdout: []byte{0, 255}, StdoutTruncated: true, StderrTruncated: true}, out)
}

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	c := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes/demo/resume", Response: "{}"},
		conformance.Exchange{Request: "POST /sandboxes/demo/timeout", JSON: `{"timeout":10}`, Response: "{}"})
	assert.NoError(t, c.ResumeSandbox(ctx, fixtureRef))
	updated, err := c.SetTimeout(ctx, fixtureRef, 10)
	require.NoError(t, err)
	assert.Equal(t, fixtureRef, updated)
	_, err = c.SetTimeout(ctx, fixtureRef, -1)
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.Fork(ctx, fixtureRef, ForkOptions{Count: -1})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)

	for name, tc := range map[string]struct {
		body string
		want error
	}{
		"array":           {`[{"id":"child"}]`, nil},
		"alternate field": {`{"sandboxes":[{"id":"child"}]}`, nil},
		"wrong shape":     {"1", sandbox.ErrUnknown},
		"missing id":      {`[{}]`, sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			c := testRoutes(t, conformance.Exchange{Request: "POST /sandboxes/demo/fork", Response: tc.body})
			children, err := c.Fork(t.Context(), fixtureRef, ForkOptions{})
			assert.ErrorIs(t, err, tc.want)
			if tc.want == nil {
				assert.Equal(t, []sandbox.SandboxRef{sandboxRef("child")}, children)
			}
		})
	}
}

func TestRequestFailures(t *testing.T) {
	const request = "GET /sandboxes/demo"
	for name, tc := range map[string]struct {
		status    int
		body      string
		err, want error
	}{
		"invalid":     {422, "invalid", nil, sandbox.ErrInvalid},
		"unavailable": {503, "{}", nil, sandbox.ErrTemporary},
		"conflict":    {409, "{}", nil, sandbox.ErrConflict},
		"state":       {409, `{"code":"sandbox_paused"}`, nil, sandbox.ErrState},
		"cancelled":   {0, "", context.Canceled, sandbox.ErrUnknown},
		"deadline":    {0, "", context.DeadlineExceeded, sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			c := testRoutes(t, conformance.Exchange{Request: request, Status: tc.status, Response: tc.body, Err: tc.err})
			_, err := c.Status(t.Context(), fixtureRef)
			assert.ErrorIs(t, err, tc.want)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := testRoutes(t).Status(ctx, fixtureRef)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, sandbox.ErrUnknown)
}
