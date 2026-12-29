package upstash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fixtureFrames struct{ *json.Decoder }

func (f fixtureFrames) ReadJSON(dst any) error { return f.Decode(dst) }

func TestLiveFrames(t *testing.T) {
	tests := []struct {
		name, frames, stdout string
		stderr               []byte
		exitCode             *int
		wantErr              error
	}{
		{name: "output cannot impersonate exit", frames: "{\"type\":\"stdout\",\"data\":\"ZXZlbnQ6IGV4aXQK\"}\n{\"type\":\"stderr\",\"data\":\"AP8=\"}\n{\"type\":\"exit\",\"code\":7}\n", stdout: "event: exit\n", stderr: []byte{0, 0xff}, exitCode: new(7)},
		{name: "missing exit stays unknown", frames: `{"type":"stdout","data":"YQ=="}`, stdout: "a", wantErr: sandbox.ErrUnknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			result, err := readSessionOutput(fixtureFrames{json.NewDecoder(strings.NewReader(test.frames))}, &stdout, &stderr)
			assert.ErrorIs(t, err, test.wantErr)
			assert.Equal(t, test.exitCode, result.ExitCode)
			assert.Equal(t, test.stdout, stdout.String())
			assert.Equal(t, test.stderr, stderr.Bytes())
		})
	}
}

func TestLiveCore(t *testing.T) {
	conformance.Live(t, liveClient(t), func() sandbox.CreateOptions { return sandbox.CreateOptions{} })
}

func TestLiveProcess(t *testing.T) {
	client := liveClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	ref, err := client.CreateWithOptions(ctx, CreateOptions{Name: conformance.RandomName("enclave-process-")})
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	conformance.WaitRunning(t, ctx, client, ref)
	conformance.Process(t, client, ref)
}

func TestLiveAttachedHeaders(t *testing.T) {
	client := liveClient(t)
	endpoint := os.Getenv("ENCLAVE_HEADER_ECHO_URL")
	if endpoint == "" {
		t.Skip("set ENCLAVE_HEADER_ECHO_URL to a trusted HTTPS header-echo endpoint for disposable credentials")
	}
	url, err := url.Parse(endpoint)
	require.NoError(t, err)
	require.Equal(t, "https", url.Scheme)
	require.NotEmpty(t, url.Hostname())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	marker := conformance.RandomName("enclave-test-")
	ref, err := client.CreateWithOptions(ctx, CreateOptions{Name: conformance.RandomName("enclave-headers-"), Runtime: "node", AttachHeaders: map[string]map[string]string{url.Hostname(): {"X-Enclave-Test": marker}}})
	conformance.CleanupSandbox(t, client, ref)
	require.NoError(t, err)
	conformance.WaitRunning(t, ctx, client, ref)
	result, err := client.Exec(ctx, ref, sandbox.Command{Argv: []string{"node", "-e", `(async()=>{const r=await fetch(process.argv[1],{signal:AbortSignal.timeout(15000)});if(!r.ok)throw Error('echo status '+r.status);const body=await r.json();const key=Object.keys(body.headers).find(k=>k.toLowerCase()==='x-enclave-test');const value=body.headers[key];const token=Array.isArray(value)?value[0]:value;console.log(JSON.stringify({token,inside:Object.values(process.env).some(v=>v.includes(token))}));})().catch(e=>{console.error(e.message);process.exit(1)})`, endpoint}})
	require.NoError(t, err)
	require.Equal(t, new(0), result.ExitCode, "echo request failed: %s", result.Stderr)
	var observed struct {
		Token  string `json:"token"`
		Inside bool   `json:"inside"`
	}
	require.NoError(t, json.Unmarshal(result.Stdout, &observed))
	require.Equal(t, marker, observed.Token)
	require.False(t, observed.Inside)
}

func TestLiveRestore(t *testing.T) {
	client := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	source, err := client.CreateWithOptions(ctx, CreateOptions{Runtime: "node"})
	conformance.CleanupSandbox(t, client, source)
	require.NoError(t, err)
	conformance.WaitRunning(t, ctx, client, source)

	probe := sandbox.Command{Argv: []string{"node", "-e", `fetch("https://example.com/", {signal:AbortSignal.timeout(8000)}).then(()=>process.exit(0),()=>process.exit(2))`}}
	result, err := client.Exec(ctx, source, probe)
	require.NoError(t, err)
	require.Equal(t, new(0), result.ExitCode, "control box must reach the external test endpoint")
	payload := []byte{0, 0xff, 0xfe, '\n'}
	const file = "enclave-restore.bin"
	require.NoError(t, client.WriteFile(ctx, source, file, bytes.NewReader(payload)))

	snapshot, err := client.CreateSnapshot(ctx, source, conformance.RandomName("enclave-egress-"))
	if snapshot.ID != "" {
		conformance.Cleanup(t, func(ctx context.Context) error { return client.DeleteSnapshot(ctx, source, snapshot.ID) })
	}
	require.NoError(t, err)
	restored, err := client.CreateFromSnapshot(ctx, snapshot.ID, RestoreOptions{NetworkPolicy: &NetworkPolicy{Mode: "deny-all"}})
	conformance.CleanupSandbox(t, client, restored)
	require.NoError(t, err)
	require.NotEqual(t, source.ID, restored.ID)
	conformance.WaitRunning(t, ctx, client, restored)
	result, err = client.Exec(ctx, restored, probe)
	require.NoError(t, err)
	require.Equal(t, new(2), result.ExitCode, "first command must not reach the external test endpoint")

	assert.Equal(t, payload, conformance.ReadContents(t, ctx, client.ReadFile, restored, file))
}

func liveClient(t *testing.T) *Client {
	t.Helper()
	conformance.RequireLive(t, "UPSTASH_BOX_API_KEY")
	client, err := New(Config{APIKey: os.Getenv("UPSTASH_BOX_API_KEY"), BaseURL: os.Getenv("UPSTASH_BOX_BASE_URL")})
	require.NoError(t, err)
	return client
}

func TestLiveLostRestore(t *testing.T) {
	conformance.RequireLive(t, "UPSTASH_BOX_API_KEY", "ENCLAVE_UPSTASH_SNAPSHOT_ID")
	if os.Getenv("ENCLAVE_TEST_LOST_RESTORE") != "1" {
		t.Skip("set ENCLAVE_TEST_LOST_RESTORE=1 to discard a real restore response")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	name := conformance.RandomName("enclave-lost-")
	guard := liveClient(t)
	var actual boxData
	attempts := 0
	transport := conformance.Transport(func(r *http.Request) (*http.Response, error) {
		attempts++
		if attempts != 1 || r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/v2/box/from-snapshot") {
			t.Fatal("unexpected restore retry")
		}
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil || resp.StatusCode/100 != 2 {
			return resp, err
		}
		defer resp.Body.Close()
		err = json.NewDecoder(resp.Body).Decode(&actual)
		if actual.ID != "" {
			conformance.CleanupSandbox(t, guard, actual.ref())
		}
		require.NoError(t, err)
		return nil, io.ErrUnexpectedEOF
	})
	client, err := New(Config{APIKey: os.Getenv("UPSTASH_BOX_API_KEY"), BaseURL: os.Getenv("UPSTASH_BOX_BASE_URL"), HTTPClient: &http.Client{Transport: transport}})
	require.NoError(t, err)
	t.Logf("recovery name %s", name)
	_, err = client.CreateFromSnapshot(ctx, os.Getenv("ENCLAVE_UPSTASH_SNAPSHOT_ID"), RestoreOptions{Name: name, NetworkPolicy: &NetworkPolicy{Mode: "deny-all"}})
	require.ErrorIs(t, err, sandbox.ErrUnknown)
	require.Equal(t, 1, attempts)
	require.NotEmpty(t, actual.ID)
	recovered := liveClient(t)
	var ref sandbox.SandboxRef
	require.Eventually(t, func() bool { ref, err = recovered.ResolveName(ctx, name); return err == nil }, time.Minute, time.Second)
	require.Equal(t, sandbox.SandboxRef{Provider: Provider, ID: actual.ID, Name: name}, ref)
	require.NoError(t, recovered.Delete(ctx, ref))
	require.Eventually(t, func() bool { _, err := recovered.Status(ctx, ref); return errors.Is(err, sandbox.ErrNotFound) }, time.Minute, time.Second)
}
