package agent_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/agent"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/upstash"
	"github.com/stretchr/testify/require"
)

// Drop ACP only after the gateway has independently observed a tool effect.
type faultProvider struct {
	*upstash.Client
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
	process, err := p.Client.OpenProcess(ctx, ref, cmd)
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
	p := &faultProvider{Client: raw.(*upstash.Client), drop: func() bool { return lose.Load() && gateway.Calls.Load() > 4 }}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	config := agent.Config{Cwd: "/tmp", ProcessIdleTimeout: time.Minute, MinimumTokenValidity: time.Minute, Launch: agent.EinoLaunch(sandbox.Command{Argv: []string{"/usr/local/bin/enclave-eino"}}),
		Provision: func(ctx context.Context, o sandbox.CreateOptions, h map[string]map[string]string) (sandbox.SandboxRef, error) {
			t.Logf("restore recovery name %s", o.RequestID)
			ref, err := p.CreateFromSnapshot(ctx, os.Getenv("ENCLAVE_UPSTASH_SNAPSHOT_ID"), upstash.RestoreOptions{Name: o.RequestID, AttachHeaders: h, NetworkPolicy: &upstash.NetworkPolicy{Mode: "custom", AllowedDomains: []string{host, probe}}})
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
		require.True(t, liveOutput(result) == fmt.Sprintf("fixture-value-%d", n))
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
		req.History[len(req.History)-1].Content = "caller-history " + liveOutput(result)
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
			req.History[len(req.History)-1].Content = "caller-history " + liveOutput(cold)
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
