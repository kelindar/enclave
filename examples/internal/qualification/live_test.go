package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/agent"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/stretchr/testify/require"
)

type liveCredentialSource struct{ token agent.Token }

func (s liveCredentialSource) Token(context.Context) (agent.Token, error) { return s.token, nil }
func staticCredential(value string) liveCredentialSource {
	return liveCredentialSource{agent.Token{Value: value, ExpiresAt: time.Now().Add(time.Hour)}}
}

// TestLiveGateway exercises a caller-installed Eino worker and reachable model
// and MCP endpoints. It requires explicit inference credentials and expected
// output to avoid calling a model or tool during the ordinary test suite.
func TestLiveGateway(t *testing.T) {
	conformance.RequireLive(t, "ENCLAVE_AGENT_PROVIDER", "ENCLAVE_AGENT_ARGV", "ENCLAVE_AGENT_MODEL_URL", "ENCLAVE_AGENT_MODEL", "ENCLAVE_AGENT_MODEL_TOKEN", "ENCLAVE_AGENT_MODEL_EXPIRES_AT", "ENCLAVE_AGENT_MCP_URL", "ENCLAVE_AGENT_MCP_TOKEN", "ENCLAVE_AGENT_MCP_EXPIRES_AT", "ENCLAVE_AGENT_MCP_PROMPT", "ENCLAVE_AGENT_EXPECTED")
	provider, opts, provision := liveProvider(t, os.Getenv("ENCLAVE_AGENT_PROVIDER"))
	var argv []string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("ENCLAVE_AGENT_ARGV")), &argv))
	cwd := os.Getenv("ENCLAVE_AGENT_CWD")
	if cwd == "" {
		cwd = "/tmp"
	}
	command := sandbox.Command{Argv: argv, Dir: cwd}
	config := agent.Config{Cwd: cwd, Launch: agent.EinoLaunch(command), Provision: provision, MinimumTokenValidity: 2 * time.Minute, ProcessIdleTimeout: time.Minute}
	source := func(prefix string) liveCredentialSource {
		expiry, err := time.Parse(time.RFC3339, os.Getenv(prefix+"_EXPIRES_AT"))
		require.NoError(t, err)
		return liveCredentialSource{agent.Token{Value: os.Getenv(prefix + "_TOKEN"), ExpiresAt: expiry}}
	}
	client, err := agent.New(provider, config)
	require.NoError(t, err)
	defer client.Close()
	request := agent.Request{Create: opts, Input: []acp.ContentBlock{acp.TextBlock(os.Getenv("ENCLAVE_AGENT_MCP_PROMPT"))}, Model: agent.ModelConfig{Name: os.Getenv("ENCLAVE_AGENT_MODEL"), BaseURL: os.Getenv("ENCLAVE_AGENT_MODEL_URL"), Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: source("ENCLAVE_AGENT_MODEL")}}, MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "application", Type: "http", Url: os.Getenv("ENCLAVE_AGENT_MCP_URL")}}, Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: source("ENCLAVE_AGENT_MCP")}}}}
	request.History = []json.RawMessage{}
	if uri := os.Getenv("ENCLAVE_AGENT_MCP_RESOURCE_URI"); uri != "" {
		request.Input = append(request.Input, acp.ResourceLinkBlock("attachment", uri))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	result := runLiveInitial(t, ctx, client, provider, request)
	t.Logf("Initial turn duration: %s", time.Since(start))
	saved := result.Session
	require.True(t, strings.Contains(result.Text(), os.Getenv("ENCLAVE_AGENT_EXPECTED")), "model did not produce the expected MCP response")
	request.Create = sandbox.CreateOptions{}
	request.Session = &saved
	request.Input = []acp.ContentBlock{acp.TextBlock("Repeat the answer from the previous turn.")}
	request.History = append(request.History, result.Messages...)
	start = time.Now()
	warm, err := client.Run(ctx, request, nil)
	require.NoError(t, err)
	require.Equal(t, saved, warm.Session)
	require.Contains(t, warm.Text(), os.Getenv("ENCLAVE_AGENT_EXPECTED"))
	t.Logf("Warm turn duration: %s", time.Since(start))
	request.History = append(request.History, warm.Messages...)
	require.NoError(t, client.Close())
	client, err = agent.New(provider, config)
	require.NoError(t, err)
	defer client.Close()
	start = time.Now()
	result, err = client.Run(ctx, request, nil)
	t.Logf("Cold continuation duration: %s", time.Since(start))
	require.NoError(t, err)
	require.Equal(t, saved, result.Session)
	require.True(t, strings.Contains(result.Text(), os.Getenv("ENCLAVE_AGENT_EXPECTED")), "agent session did not retain the prior answer")
}

func runLiveInitial(t *testing.T, ctx context.Context, client *agent.Client, provider sandbox.Provider, request agent.Request) agent.Result {
	t.Helper()
	var saved agent.SessionRef
	result, err := client.Run(ctx, request, func(event agent.Event) error {
		if event.Type == agent.SessionReady {
			saved = *event.Session
			conformance.CleanupSandbox(t, provider, saved.Sandbox)
		}
		return nil
	})
	if saved.Sandbox.ID == "" {
		conformance.CleanupSandbox(t, provider, result.Session.Sandbox)
	}
	require.NoError(t, err)
	require.Equal(t, saved, result.Session)
	return result
}

func liveProvider(t *testing.T, name string) (agent.Provider, sandbox.CreateOptions, agent.Provision) {
	t.Helper()
	var source sandbox.Source
	var provision agent.Provision
	var opts sandbox.CreateOptions
	switch name {
	case "Upstash":
		conformance.RequireLive(t, "UPSTASH_BOX_API_KEY")
		key := os.Getenv("UPSTASH_BOX_API_KEY")
		endpoint := upstash.WithEndpoint(os.Getenv("UPSTASH_BOX_BASE_URL"))
		source = upstash.New(key, endpoint, upstash.WithRuntime("node"))
		provision = func(ctx context.Context, _ sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
			p := upstash.New(key, endpoint, upstash.WithRuntime("node"), upstash.WithHeaders(headers))
			return sandbox.Create(ctx, p, conformance.RandomName("enclave-agent-"))
		}
	case "Sprites":
		conformance.RequireLive(t, "SPRITES_TOKEN")
		source = sprites.New(os.Getenv("SPRITES_TOKEN"))
		opts.RequestID = conformance.RandomName("enclave-agent-")
	case "Cloudflare":
		conformance.RequireLive(t, "ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
		source = cloudflare.New(os.Getenv("ENCLAVE_CLOUDFLARE_URL"), os.Getenv("ENCLAVE_CLOUDFLARE_TOKEN"))
		opts = conformance.RecoveryOptions()
	case "Munito":
		conformance.RequireLive(t, "MUNITO_API_KEY")
		source = munito.New(os.Getenv("MUNITO_API_KEY"), munito.WithEndpoint(os.Getenv("MUNITO_ENDPOINT")))
		opts = conformance.RecoveryOptions()
	default:
		t.Fatalf("unknown provider %s", strings.TrimSpace(name))
	}
	binding, err := sandbox.Bind(source)
	require.NoError(t, err)
	return sandbox.ProviderOf(binding), opts, provision
}

// TestLiveEino uses a disposable sandbox and its own deterministic HTTPS
// inference/MCP fixture, so it needs provider credentials but no model account.
func TestLiveEino(t *testing.T) {
	for _, name := range []string{"Upstash", "Sprites", "Cloudflare", "Munito"} {
		t.Run(name, func(t *testing.T) {
			provider, opts, provision := liveProvider(t, name)
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
			defer cancel()
			var ref sandbox.SandboxRef
			var err error
			if provision != nil {
				ref, err = provision(ctx, opts, nil)
			} else {
				ref, err = provider.Create(ctx, opts)
			}
			conformance.CleanupSandbox(t, provider, ref)
			require.NoError(t, err)
			status, err := provider.Status(ctx, ref)
			require.NoError(t, err)
			if status.State == sandbox.Pending {
				conformance.WaitRunning(t, ctx, provider, ref)
			}
			architecture := runEinoSetup(t, ctx, provider, ref, "uname", "-m")
			arch := "amd64"
			if strings.TrimSpace(architecture) == "aarch64" || strings.TrimSpace(architecture) == "arm64" {
				arch = "arm64"
			} else {
				require.Equal(t, "x86_64", strings.TrimSpace(architecture))
			}
			remoteDir := path.Join("/tmp", conformance.RandomName("enclave-eino-"))
			runEinoSetup(t, ctx, provider, ref, "mkdir", "-p", remoteDir)
			worker := path.Join(remoteDir, "worker")
			fixture := path.Join(remoteDir, "gateway")
			uploadEinoBinary(t, ctx, provider, ref, arch, "github.com/kelindar/enclave/cmd/enclave-eino", worker)
			uploadEinoBinary(t, ctx, provider, ref, arch, "./testdata/eino-gateway", fixture)
			ca := path.Join(remoteDir, "fixture-ca.pem")
			gateway, endpoint := startEinoGateway(t, ctx, provider, ref, fixture, ca, "127.0.0.1:0")
			defer func() { _ = gateway.Close() }()
			command := sandbox.Command{Argv: []string{worker}, Dir: remoteDir, Env: map[string]string{"SSL_CERT_FILE": ca}}
			launch := agent.EinoLaunch(command)
			launches := 0
			restartGateway := false
			config := agent.Config{Cwd: remoteDir, ProcessIdleTimeout: time.Minute, Launch: agent.Launch{Eino: true, Validate: launch.Validate, Start: func(ctx context.Context, p sandbox.Provider, ref sandbox.SandboxRef, model agent.ModelConfig, token agent.Token) (sandbox.Command, error) {
				// Enclave has recovered the paused sandbox before launching the worker.
				if restartGateway {
					var address string
					gateway, address = startEinoGateway(t, ctx, provider, ref, fixture, ca, strings.TrimPrefix(endpoint, "https://"))
					require.Equal(t, endpoint, address)
					restartGateway = false
				}
				launches++
				return launch.Start(ctx, p, ref, model, token)
			}}}
			client, err := agent.New(provider, config)
			require.NoError(t, err)
			defer client.Close()
			request := agent.Request{Sandbox: &ref, History: []json.RawMessage{},
				Model:      agent.ModelConfig{BaseURL: endpoint + "/v1", Name: "fixture", Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: staticCredential("fixture-model-1")}},
				MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "fixture", Url: endpoint + "/mcp", Type: "http"}}, Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: staticCredential("fixture-mcp-1")}}},
			}
			var session agent.SessionRef
			for turn := 1; turn <= 3; turn++ {
				if turn == 3 {
					require.NoError(t, client.Close())
					if box, ok := provider.(interface {
						Pause(context.Context, sandbox.SandboxRef) error
					}); ok {
						require.NoError(t, gateway.Stdin().Close())
						result, err := gateway.Wait()
						require.NoError(t, err)
						require.Equal(t, new(0), result.ExitCode)
						require.NoError(t, box.Pause(ctx, session.Sandbox))
						restartGateway = true
					}
					client, err = agent.New(provider, config)
					require.NoError(t, err)
					defer client.Close()
					request.Model.Auth.Source = staticCredential("fixture-model-2")
					request.MCPServers[0].Auth.Source = staticCredential("fixture-mcp-2")
				}
				request.Input = []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("turn %d", turn))}
				start := time.Now()
				result, err := client.Run(ctx, request, nil)
				require.NoError(t, err)
				require.Equal(t, fmt.Sprintf("fixture-value-%d", turn), result.Text())
				require.Len(t, result.Messages, 4)
				var call struct {
					Calls []struct{ ID string } `json:"tool_calls"`
				}
				var reply struct {
					ID string `json:"tool_call_id"`
				}
				require.NoError(t, json.Unmarshal(result.Messages[1], &call))
				require.NoError(t, json.Unmarshal(result.Messages[2], &reply))
				require.Len(t, call.Calls, 1)
				require.Equal(t, call.Calls[0].ID, reply.ID)
				if turn == 1 {
					session = result.Session
				} else {
					require.Equal(t, session, result.Session)
				}
				request.Sandbox = nil
				request.Session = &session
				request.History = append(request.History, result.Messages...)
				t.Logf("turn %d completed in %s (worker launches: %d)", turn, time.Since(start), launches)
				if turn == 2 {
					require.Equal(t, 1, launches, "warm turn must reuse the process")
				}
			}
			require.Equal(t, 2, launches, "cold continuation must launch once more")
			require.NoError(t, client.DeleteSandbox(ctx, session.Sandbox))
			_, err = client.Run(ctx, agent.Request{Session: &session, Input: []acp.ContentBlock{acp.TextBlock("deleted")}}, nil)
			require.ErrorIs(t, err, sandbox.ErrNotFound)
		})
	}
}

func startEinoGateway(t *testing.T, ctx context.Context, opener sandbox.ProcessOpener, ref sandbox.SandboxRef, fixture, ca, addr string) (sandbox.Process, string) {
	t.Helper()
	gateway, err := opener.OpenProcess(ctx, ref, sandbox.Command{Argv: []string{fixture, ca, addr}, Dir: path.Dir(fixture)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = gateway.Close() })
	go func() { _, _ = io.Copy(io.Discard, gateway.Stderr()) }()
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(gateway.Stdout())
		scanner.Scan()
		ready <- scanner.Text()
	}()
	select {
	case endpoint := <-ready:
		require.True(t, strings.HasPrefix(endpoint, "https://127.0.0.1:"), "fixture did not report its HTTPS address")
		return gateway, endpoint
	case <-ctx.Done():
		t.Fatal("fixture gateway startup timed out")
		return nil, ""
	}
}

func uploadEinoBinary(t *testing.T, ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef, arch, pkg, remote string) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "binary")
	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags=-s -w", "-o", local, pkg)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	input, err := os.Open(local)
	require.NoError(t, err)
	defer input.Close()
	compressed, err := os.CreateTemp(t.TempDir(), "binary-*.gz")
	require.NoError(t, err)
	defer compressed.Close()
	writer := gzip.NewWriter(compressed)
	_, err = io.Copy(writer, input)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	_, err = compressed.Seek(0, io.SeekStart)
	require.NoError(t, err)
	require.NoError(t, provider.WriteFile(ctx, ref, remote+".gz", compressed), "upload %s", pkg)
	runEinoSetup(t, ctx, provider, ref, "gzip", "-d", remote+".gz")
	runEinoSetup(t, ctx, provider, ref, "chmod", "700", remote)
}

func runEinoSetup(t *testing.T, ctx context.Context, p sandbox.Provider, ref sandbox.SandboxRef, args ...string) string {
	t.Helper()
	result, err := p.Exec(ctx, ref, sandbox.Command{Argv: args})
	require.NoError(t, err)
	require.NotNil(t, result.ExitCode, "setup %s", args[0])
	require.Zero(t, *result.ExitCode, "setup %s: %s", args[0], result.Stderr)
	return string(result.Stdout)
}

type snapshotClient interface {
	agent.Provider
	sandbox.HeaderProvisioner
	sandbox.SandboxResumer
}

// Drop ACP only after the gateway has independently observed a tool effect.
type faultProvider struct {
	snapshotClient
	drop   func() bool
	starts int
}
type faultProcess struct {
	sandbox.Process
	reader io.Reader
	drop   func() bool
}

func (p *faultProcess) Stdout() io.Reader { return p }
func (p *faultProcess) Read(buf []byte) (int, error) {
	n, err := p.reader.Read(buf)
	if p.drop() {
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}
func (p *faultProvider) OpenProcess(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	p.starts++
	process, err := p.snapshotClient.OpenProcess(ctx, ref, cmd)
	if err != nil {
		return nil, err
	}
	return &faultProcess{process, process.Stdout(), p.drop}, nil
}

// Both dedicated HTTPS origins forward to this test's loopback listener.
func TestLiveUpstashSnapshot(t *testing.T) {
	conformance.RequireLive(t, "UPSTASH_BOX_API_KEY", "ENCLAVE_UPSTASH_SNAPSHOT_ID", "ENCLAVE_FIXTURE_HOST", "ENCLAVE_PROBE_HOST")
	host, probe := os.Getenv("ENCLAVE_FIXTURE_HOST"), os.Getenv("ENCLAVE_PROBE_HOST")
	for _, h := range []string{host, probe} {
		require.Regexp(t, `^[a-z0-9.-]+$`, h)
	}
	require.NotEqual(t, host, probe)
	gateway := &conformance.EinoGateway{LocalTool: true}
	handler := gateway.Handler()
	tokens := []string{rand.Text(), rand.Text()}
	var index atomic.Int32
	var expected atomic.Value
	expected.Store("")
	var bad, probed atomic.Bool
	listener, err := net.Listen("tcp4", "127.0.0.1:18791")
	require.NoError(t, err)
	server := http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == probe && r.URL.Path == "/probe" {
			if len(r.Header.Values("Authorization")) != 0 {
				bad.Store(true)
			}
			probed.Store(true)
			w.WriteHeader(204)
			return
		}
		i := index.Load()
		if r.Host != host || len(r.Header.Values("Authorization")) != 1 || r.Header.Get("Authorization") != "Bearer "+tokens[i] || r.Method == "POST" && r.Header.Get(einowire.TurnHeader) != expected.Load() {
			bad.Store(true)
			w.WriteHeader(403)
			return
		}
		// Translate only after checking the original bearer. Never echo it.
		service := "model"
		if r.URL.Path == "/mcp" {
			service = "mcp"
		}
		r.Header.Set("Authorization", fmt.Sprintf("Bearer fixture-%s-%d", service, i+1))
		handler.ServeHTTP(w, r)
	})}
	go server.Serve(listener)
	defer server.Close()
	raw, _, _ := liveProvider(t, "Upstash")
	var lose atomic.Bool
	p := &faultProvider{snapshotClient: raw.(snapshotClient), drop: func() bool { return lose.Load() && gateway.Calls.Load() > 4 }}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	config := agent.Config{Cwd: "/tmp", ProcessIdleTimeout: time.Minute, MinimumTokenValidity: time.Minute, Launch: agent.EinoLaunch(sandbox.Command{Argv: []string{"/usr/local/bin/enclave-eino"}}),
		Provision: func(ctx context.Context, o sandbox.CreateOptions, h map[string]map[string]string) (sandbox.SandboxRef, error) {
			t.Logf("restore recovery name %s", o.RequestID)
			provider := upstash.New(os.Getenv("UPSTASH_BOX_API_KEY"), upstash.WithEndpoint(os.Getenv("UPSTASH_BOX_BASE_URL")),
				upstash.WithSnapshot(os.Getenv("ENCLAVE_UPSTASH_SNAPSHOT_ID")), upstash.WithHeaders(h), upstash.WithAllowedDomains(host, probe))
			ref, err := sandbox.Create(ctx, provider, o.RequestID)
			conformance.CleanupSandbox(t, p, ref)
			return ref, err
		}}
	newClient := func() *agent.Client { c, err := agent.New(p, config); require.NoError(t, err); return c }
	c := newClient()
	defer func() { _ = c.Close() }()
	req := agent.Request{Model: agent.ModelConfig{Name: "fixture", BaseURL: "https://" + host + "/v1"}, MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "fixture", Type: "http", Url: "https://" + host + "/mcp"}}}}, Settings: agent.EinoSettings{LocalTools: []string{"shell"}}}
	check := func(v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		for _, token := range tokens {
			if strings.Contains(string(data), token) {
				return errors.New("credential leaked")
			}
		}
		return nil
	}
	var tools int
	run := func(ctx context.Context, prompt string) (agent.Result, error) {
		req.TurnID = rand.Text()
		expected.Store(req.TurnID)
		req.Input = []acp.ContentBlock{acp.TextBlock(prompt), acp.ResourceLinkBlock("attachment", "fixture://attachment")}
		r, err := c.Run(ctx, req, func(e agent.Event) error {
			if e.TurnID != req.TurnID {
				return errors.New("wrong event turn")
			}
			if e.Tool != nil && e.Tool.Status == "completed" {
				tools++
			}
			return check(e)
		})
		require.False(t, bad.Load(), "gateway rejected credential, host or turn")
		require.NoError(t, check(r))
		require.Equal(t, req.TurnID, r.TurnID)
		return r, err
	}
	bind := func(i int) []agent.EndpointCredential {
		return []agent.EndpointCredential{{Delivery: agent.External, URL: "https://" + host, Source: staticCredential(tokens[i])}}
	}
	remove := func(ref sandbox.SandboxRef) {
		require.NoError(t, c.DeleteSandbox(ctx, ref))
		require.Eventually(t, func() bool { _, err := p.Status(ctx, ref); return errors.Is(err, sandbox.ErrNotFound) }, time.Minute, time.Second)
	}
	marker := "/tmp/" + rand.Text()
	for n := 1; n <= 3; n++ {
		if n != 2 {
			req.Create.RequestID = conformance.RandomName("enclave-snapshot-")
			req.Outbound = bind(int(index.Load()))
			req.Session = nil
		}
		wantCalls := gateway.Calls.Load() + 1
		result, err := run(ctx, fmt.Sprintf("turn %d", n))
		require.NoError(t, err)
		require.True(t, result.Complete())
		require.True(t, result.Text() == fmt.Sprintf("fixture-value-%d", n))
		require.Equal(t, int(wantCalls), tools)
		require.Equal(t, wantCalls, gateway.Calls.Load())
		if n == 2 {
			require.Equal(t, 1, p.starts)
			require.Equal(t, *req.Session, result.Session)
		}
		req.Session = &result.Session
		req.Create = sandbox.CreateOptions{}
		req.Outbound = nil
		req.History = append(req.History, result.Messages...)
		require.NoError(t, agent.ValidateHistory(req.History))
		editLastMessage(t, req.History, "caller-history "+result.Text())
		ref := result.Session.Sandbox
		if n != 2 {
			probed.Store(false)
			runEinoSetup(t, ctx, p, ref, "curl", "-fsS", "https://"+probe+"/probe")
			require.True(t, probed.Load() && !bad.Load())
			require.NoError(t, check(runEinoSetup(t, ctx, p, ref, "env")))
		}
		if n == 1 {
			runEinoSetup(t, ctx, p, ref, "touch", marker)
		}
		if n == 2 {
			require.True(t, gateway.SawHistory.Load())
			require.NoError(t, c.Close())
			c = newClient()
			turn, stop := context.WithCancel(ctx)
			go func() {
				select {
				case <-gateway.Blocked:
					stop()
				case <-turn.Done():
				}
			}()
			cancelled, err := run(turn, "cancel-turn")
			stop()
			require.NoError(t, err)
			require.Equal(t, acp.StopReasonCancelled, cancelled.StopReason)
			gateway.SawHistory.Store(false)
			cold, err := run(ctx, "cold turn 2")
			require.NoError(t, err)
			require.Equal(t, *req.Session, cold.Session)
			require.True(t, cold.Complete() && gateway.SawHistory.Load())
			req.History = append(req.History, cold.Messages...)
			require.NoError(t, agent.ValidateHistory(req.History))
			editLastMessage(t, req.History, "caller-history "+cold.Text())
			_, err = run(ctx, "auth-turn")
			require.ErrorIs(t, err, sandbox.ErrAuth)
			req.Outbound = bind(1)
			_, err = run(ctx, "replacement")
			require.ErrorIs(t, err, agent.ErrRecreationRequired)
			remove(ref)
			index.Store(1)
			gateway.SawHistory.Store(false)
		}
		if n == 3 {
			require.True(t, gateway.SawHistory.Load())
			runEinoSetup(t, ctx, p, ref, "test", "!", "-e", marker)
			lose.Store(true)
			_, err = run(ctx, "turn 3")
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			require.Equal(t, sandbox.Unknown, failure.Outcome)
			require.Equal(t, int32(5), gateway.Calls.Load())
			remove(ref)
		}
	}
}

func editLastMessage(t *testing.T, history []json.RawMessage, text string) {
	t.Helper()
	last := len(history) - 1
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(history[last], &m))
	m["content"], _ = json.Marshal(text)
	var err error
	history[last], err = json.Marshal(m)
	require.NoError(t, err)
}
