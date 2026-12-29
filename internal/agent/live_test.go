package agent_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/agent"
	"github.com/kelindar/enclave/internal/cloudflare"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/munito"
	"github.com/kelindar/enclave/internal/sprites"
	"github.com/kelindar/enclave/internal/upstash"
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
	request.History = []*schema.Message{}
	if uri := os.Getenv("ENCLAVE_AGENT_MCP_RESOURCE_URI"); uri != "" {
		request.Input = append(request.Input, acp.ResourceLinkBlock("attachment", uri))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	result := runLiveInitial(t, ctx, client, provider, request)
	t.Logf("Initial turn duration: %s", time.Since(start))
	saved := result.Session
	require.True(t, strings.Contains(liveOutput(result), os.Getenv("ENCLAVE_AGENT_EXPECTED")), "model did not produce the expected MCP response")
	request.Create = sandbox.CreateOptions{}
	request.Session = &saved
	request.Input = []acp.ContentBlock{acp.TextBlock("Repeat the answer from the previous turn.")}
	request.History = append(request.History, result.Messages...)
	start = time.Now()
	warm, err := client.Run(ctx, request, nil)
	require.NoError(t, err)
	require.Equal(t, saved, warm.Session)
	require.Contains(t, liveOutput(warm), os.Getenv("ENCLAVE_AGENT_EXPECTED"))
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
	require.True(t, strings.Contains(liveOutput(result), os.Getenv("ENCLAVE_AGENT_EXPECTED")), "agent session did not retain the prior answer")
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

func liveOutput(result agent.Result) string {
	var answer strings.Builder
	for _, part := range result.Output {
		if part.Text != nil {
			answer.WriteString(part.Text.Text)
		}
	}
	return answer.String()
}

func liveProvider(t *testing.T, name string) (agent.Provider, sandbox.CreateOptions, agent.Provision) {
	t.Helper()
	switch name {
	case "Upstash":
		conformance.RequireLive(t, "UPSTASH_BOX_API_KEY")
		p, err := upstash.New(upstash.Config{APIKey: os.Getenv("UPSTASH_BOX_API_KEY"), BaseURL: os.Getenv("UPSTASH_BOX_BASE_URL")})
		require.NoError(t, err)
		return p, sandbox.CreateOptions{}, func(ctx context.Context, _ sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
			return p.CreateWithOptions(ctx, upstash.CreateOptions{Name: conformance.RandomName("enclave-agent-"), Runtime: "node", AttachHeaders: headers})
		}
	case "Sprites":
		conformance.RequireLive(t, "SPRITES_TOKEN")
		p, err := sprites.New(sprites.Config{Token: os.Getenv("SPRITES_TOKEN")})
		require.NoError(t, err)
		name, err := sprites.NewName("enclave-agent")
		require.NoError(t, err)
		return p, sandbox.CreateOptions{RequestID: name}, nil
	case "Cloudflare":
		conformance.RequireLive(t, "ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
		p, err := cloudflare.New(cloudflare.Config{Endpoint: os.Getenv("ENCLAVE_CLOUDFLARE_URL"), Authenticate: func(r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+os.Getenv("ENCLAVE_CLOUDFLARE_TOKEN"))
			return nil
		}})
		require.NoError(t, err)
		return p, conformance.RecoveryOptions(), nil
	case "Munito":
		conformance.RequireLive(t, "MUNITO_API_KEY")
		p, err := munito.New(munito.Config{APIKey: os.Getenv("MUNITO_API_KEY"), Endpoint: os.Getenv("MUNITO_ENDPOINT")})
		require.NoError(t, err)
		return p, conformance.RecoveryOptions(), nil
	default:
		t.Fatalf("unknown provider %s", strings.TrimSpace(name))
		return nil, sandbox.CreateOptions{}, nil
	}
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
			uploadEinoBinary(t, ctx, provider, ref, arch, "../../cmd/enclave-eino", worker)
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
			request := agent.Request{Sandbox: &ref, History: []*schema.Message{},
				Model:      agent.ModelConfig{BaseURL: endpoint + "/v1", Name: "fixture", Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: staticCredential("fixture-model-1")}},
				MCPServers: []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Name: "fixture", Url: endpoint + "/mcp", Type: "http"}}, Auth: agent.EndpointCredential{Delivery: agent.Internal, Source: staticCredential("fixture-mcp-1")}}},
			}
			var session agent.SessionRef
			for turn := 1; turn <= 3; turn++ {
				if turn == 3 {
					require.NoError(t, client.Close())
					if box, ok := provider.(*upstash.Client); ok {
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
				require.Equal(t, fmt.Sprintf("fixture-value-%d", turn), liveOutput(result))
				require.Len(t, result.Messages, 4)
				require.Len(t, result.Messages[1].ToolCalls, 1)
				require.Equal(t, result.Messages[1].ToolCalls[0].ID, result.Messages[2].ToolCallID)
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
