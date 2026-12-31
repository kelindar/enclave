package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kelindar/enclave/driver/sprites/internal/sprites"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These examples are compile-checked references. They intentionally have no
// Output directive: running them would mutate a real Sprite.
func Example_clientLifecycle() {
	ctx, client, ref := exampleExisting()
	demo.Must(client.ResolveName(ctx, ref.Name))
	demo.Must(client.ListSprites(ctx, sprites.ListOptions{}))
}

func Example_clientCommands() {
	ctx, client, ref := exampleExisting()
	cmd := sandbox.Command{Argv: []string{"printf", "hello\n"}}

	demo.Must(client.Exec(ctx, ref, cmd))
	demo.Must(client.ExecHTTPStream(ctx, ref, cmd, io.Discard, io.Discard))
}

func Example_processAttachment() {
	ctx, client, ref := exampleExisting()
	p := demo.Must(client.OpenProcess(ctx, ref, sandbox.Command{Argv: []string{"cat"}}))
	defer p.Close()
	go io.Copy(io.Discard, p.Stderr())
	demo.Must(p.Stdin().Write([]byte("hello\n")))
	demo.Must(io.ReadFull(p.Stdout(), make([]byte, len("hello\n"))))
	command := p.(sandbox.ReferencedProcess).Ref()
	if command.ID == "" {
		return
	}
	demo.Check(p.Close())
	attached := demo.Must(client.AttachProcess(ctx, command))
	defer attached.Close()
	go io.Copy(io.Discard, attached.Stderr())
	demo.Check(attached.Stdin().Close())
	demo.Must(io.Copy(io.Discard, attached.Stdout()))
	demo.Must(attached.Wait())
}

func Example_clientFiles() {
	ctx, client, ref := exampleExisting()
	const file = "/tmp/enclave-example.txt"
	readOpts := sprites.FileListOptions{WorkingDir: "/tmp", Pattern: "*.txt", Recursive: true}
	mutateOpts := sprites.FileMutationOptions{WorkingDir: "/tmp", AsRoot: true, Recursive: true, PreserveAttrs: true}

	demo.Check(client.WriteFile(ctx, ref, file, strings.NewReader("hello\n")))
	demo.Must(client.ListFiles(ctx, ref, "/tmp"))
	demo.Must(client.ListFilesWithOptions(ctx, ref, "/tmp", readOpts))
	demo.Must(client.StatFile(ctx, ref, file))
	demo.Check(client.CopyFile(ctx, ref, file, file+".copy", false))
	demo.Check(client.CopyFileWithOptions(ctx, ref, file, file+".copy2", mutateOpts))
	demo.Check(client.RenameFile(ctx, ref, file+".copy", file+".renamed"))
	demo.Check(client.RenameFileWithOptions(ctx, ref, file+".copy2", file+".renamed2", mutateOpts))
	demo.Check(client.DeleteFile(ctx, ref, file+".renamed", false))
	demo.Check(client.DeleteFileWithOptions(ctx, ref, file+".renamed2", mutateOpts))
	demo.Check(client.ChmodFile(ctx, ref, file, "0644", false))
	demo.Check(client.ChmodFileWithOptions(ctx, ref, file, "0644", mutateOpts))
	demo.Check(client.ChownFile(ctx, ref, file, -1, 1000, false))
	demo.Check(client.ChownFileWithOptions(ctx, ref, file, -1, 1000, mutateOpts))
}

func Example_clientCheckpointsAndSessions() {
	ctx, client, ref := exampleExisting()

	demo.Must(client.ListCheckpoints(ctx, ref, sprites.CheckpointListOptions{IncludeAuto: true, IncludeUnhealthy: true, History: "all"}))
	demo.Must(client.GetCheckpoint(ctx, ref, "checkpoint-id"))
	demo.Must(client.ListSessions(ctx, ref))
	demo.Must(client.KillSession(ctx, ref, "session-id", "TERM"))
}

func Example_clientTerminals() {
	ctx, client, ref := exampleExisting()
	shell := sandbox.Command{Argv: []string{"sh"}}

	terminal := demo.Must(client.OpenTerminal(ctx, ref, shell))
	_, _ = terminal.Read(make([]byte, 1024))
	_, _ = terminal.Write([]byte("echo ready\n"))
	demo.Check(terminal.Resize(100, 30))
	_, _ = terminal.ExitCode()
	demo.Check(terminal.Close())

	terminal = demo.Must(client.OpenTerminalWithOptions(ctx, ref, shell, sprites.TerminalOptions{Rows: 30, Cols: 100}))
	demo.Check(terminal.Close())
	attached := demo.Must(client.AttachTerminal(ctx, sandbox.CommandRef{Sandbox: ref, ID: "session-id"}))
	if session, ok := attached.(sprites.SessionTerminal); ok {
		_ = session.SessionID()
	}
	demo.Check(attached.Close())
}

func Example_clientServices() {
	ctx, client, ref := exampleExisting()
	spec := sprites.ServiceSpec{Cmd: "./server", Dir: "/app", HTTPPort: new(8080)}

	demo.Must(client.CreateService(ctx, ref, "web", spec))
	defer func() { demo.Check(client.DeleteService(ctx, ref, "web")) }()
	opts := sprites.ServiceActionOptions{Duration: time.Second}
	demo.Must(client.CreateServiceWithOptions(ctx, ref, "web", spec, opts))
	demo.Must(client.ListServices(ctx, ref))
	demo.Must(client.GetService(ctx, ref, "web"))

	printEvent := func(event *sprites.ServiceLogEvent) error {
		fmt.Print(event.Data)
		return nil
	}
	demo.Check(demo.Must(client.StartService(ctx, ref, "web", opts)).ProcessAll(printEvent))
	logs := demo.Must(client.ServiceLogs(ctx, ref, "web"))
	if event, err := logs.Next(); err != io.EOF {
		demo.Check(err)
		demo.Check(printEvent(event))
	}
	demo.Check(logs.Close())
	demo.Check(demo.Must(client.GetServiceLogs(ctx, ref, "web")).Close())
	demo.Check(client.SignalService(ctx, ref, "web", "TERM"))
	demo.Check(demo.Must(client.RestartService(ctx, ref, "web", opts)).ProcessAll(printEvent))
	demo.Check(demo.Must(client.StopService(ctx, ref, "web", sprites.ServiceActionOptions{Timeout: time.Second})).ProcessAll(printEvent))
}

func Example_clientPoliciesAndURL() {
	ctx, client, ref := exampleExisting()
	network := sprites.NetworkPolicy{Rules: []sprites.NetworkPolicyRule{{Domain: "api.example.com", Action: "allow"}}}
	privileges := sprites.PrivilegesPolicy{Profile: "minimal", NoNewPrivileges: true}
	resources := sprites.ResourcesPolicy{Memory: sprites.MemoryPolicy{LimitMB: 512, Autoscale: true}}

	demo.Must(client.GetNetworkPolicy(ctx, ref))
	demo.Check(client.SetNetworkPolicy(ctx, ref, network))
	demo.Check(client.UpdateNetworkPolicy(ctx, ref, network))
	demo.Must(client.GetPrivilegesPolicy(ctx, ref))
	demo.Check(client.SetPrivilegesPolicy(ctx, ref, privileges))
	demo.Check(client.DeletePrivilegesPolicy(ctx, ref))
	demo.Must(client.GetResourcesPolicy(ctx, ref))
	demo.Check(client.SetResourcesPolicy(ctx, ref, resources))
	demo.Check(client.DeleteResourcesPolicy(ctx, ref))

	url, settings, err := client.GetURL(ctx, ref)
	_, _ = url, settings
	demo.Check(err)
	demo.Check(client.Update(ctx, ref, sprites.UpdateOptions{
		Labels:      new([]string{"environment=example"}),
		URLSettings: &sprites.URLSettings{Auth: sprites.PublicURLAuth},
	}))
}

func exampleExisting() (context.Context, *sprites.Client, sandbox.SandboxRef) {
	client := demo.Must(newClient(nil))
	return context.Background(), client, sandbox.SandboxRef{
		Provider: "sprites",
		ID:       "sprite-id",
		Name:     "sprite-name",
	}
}

func TestProviderExamples(t *testing.T) { demo.CheckExamples(t, (*sprites.Client)(nil)) }

type step struct{ Stage, Request, Response, Input string }

func TestWalkthrough(t *testing.T) {
	data, err := os.ReadFile("testdata/walkthrough.json")
	require.NoError(t, err)
	var steps []step
	require.NoError(t, json.Unmarshal(data, &steps))
	require.NotEmpty(t, steps)
	t.Run("restore", func(t *testing.T) {
		assert.NoError(t, runWalkthrough(t, steps, ""))
	})
	for _, action := range steps {
		t.Run(action.Stage, func(t *testing.T) {
			err := runWalkthrough(t, steps, action.Stage)
			assert.ErrorContains(t, err, action.Stage)
			assert.ErrorIs(t, err, sandbox.ErrTemporary)
		})
	}
	for name, entries := range map[string]string{
		"missing":      "[]",
		"unidentified": `[{"comment":"before editing the example file"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			last := slices.IndexFunc(steps, func(s step) bool { return s.Stage == "list checkpoints" })
			require.GreaterOrEqual(t, last, 0)
			script := slices.Clone(steps[:last+1])
			script[last].Response = entries
			assert.ErrorContains(t, runWalkthrough(t, script, ""), "new checkpoint was not found")
		})
	}
}

func runWalkthrough(t *testing.T, steps []step, fail string) error {
	t.Helper()
	var requests []conformance.Exchange
	for _, step := range steps {
		lookup := conformance.Exchange{Request: "GET /v1/sprites/demo", Response: `{"id":"s1","name":"demo"}`}
		if step.Stage == fail {
			lookup.Status = http.StatusServiceUnavailable
			requests = append(requests, lookup)
			break
		}
		requests = append(requests, lookup)
		if step.Request == "" {
			continue
		}
		action := conformance.Exchange{Request: step.Request, Response: step.Response}
		if step.Input != "" {
			action.Check = func(r *http.Request) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				assert.Equal(t, step.Input, string(body))
			}
		}
		requests = append(requests, action)
	}
	endpoint := conformance.Socket(t, func(conn *websocket.Conn, r *http.Request) {
		if r.URL.Query().Get("stdin") == "true" {
			echoDuplex(t, conn)
		}
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte{3, 7}))
	})
	client, err := sprites.New(sprites.Config{Endpoint: endpoint, HTTPClient: &http.Client{Transport: conformance.HTTP(t, nil, requests...)}})
	require.NoError(t, err)
	return walkthrough(t.Context(), client, sandbox.SandboxRef{Provider: "sprites", ID: "s1", Name: "demo"}, sandbox.Status{Native: "running"})
}

func echoDuplex(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	for range 2 {
		_, frame, err := conn.ReadMessage()
		if !assert.NoError(t, err) || !assert.NotEmpty(t, frame) {
			return
		}
		assert.Equal(t, byte(0), frame[0])
		frame[0] = 1
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, frame))
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte("\x02diagnostic\n")))
	}
	_, eof, err := conn.ReadMessage()
	assert.NoError(t, err)
	assert.Equal(t, []byte{4}, eof)
}

func TestDiagnostics(t *testing.T) {
	t.Setenv("SPRITES_TOKEN", "fixture")
	_, err := newClient(nil)
	require.NoError(t, err)
	for _, code := range []*int{nil, new(1)} {
		assert.ErrorContains(t, checkExit(sandbox.Result{ExitCode: code}, nil), "exit with code 7")
	}
	prev := log.Writer()
	t.Cleanup(func() { log.SetOutput(prev) })
	for name, tc := range map[string]struct {
		err     error
		visible bool
	}{
		"no failure": {},
		"missing id": {err: &sandbox.Error{}},
		"secret":     {err: &sandbox.Error{RequestID: "contains-secret"}},
		"safe":       {err: &sandbox.Error{RequestID: "req-17"}, visible: true},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			log.SetOutput(&buf)
			reportRequest(tc.err, "secret")
			assert.Equal(t, tc.visible, strings.Contains(buf.String(), "req-17"))
			assert.NotContains(t, buf.String(), "secret")
		})
	}
}
