package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kelindar/enclave/driver/sprites/internal/sprites"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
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
