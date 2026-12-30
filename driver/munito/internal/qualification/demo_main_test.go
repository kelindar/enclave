package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/kelindar/enclave/driver/munito/internal/munito"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

// These examples intentionally have no Output blocks. They are compile-checked
// usage references; the runnable lifecycle is in demo_main.go.
func Example_lifecycle() {
	ctx, c, _ := munitoExample()

	created := demo.Must(c.CreateWithOptions(ctx, munito.CreateOptions{
		RequestID: "example-create-options",
		Template:  "base",
	}))
	demo.Check(c.Delete(ctx, created))
}

func Example_commands() {
	ctx, c, ref := munitoExample()
	cmd := sandbox.Command{Argv: []string{"printf", "hello\n"}}

	_ = demo.Must(c.ExecStream(ctx, ref, cmd, os.Stdout, os.Stderr))

	job := demo.Must(c.StartCommand(ctx, ref, sandbox.Command{Argv: []string{"sleep", "30"}}))
	_ = demo.Must(c.StartCommandWithOptions(ctx, ref, cmd, munito.BackgroundOptions{TimeoutSeconds: 30}))
	_ = demo.Must(c.GetCommand(ctx, job, 0, 0))
	_ = demo.Must(c.ListCommands(ctx, ref))
	_ = demo.Must(c.SignalCommand(ctx, job, 15))
	demo.Check(c.DeleteCommand(ctx, job))
}

func Example_files() {
	ctx, c, ref := munitoExample()
	const file = "/workspace/example.txt"

	demo.Check(c.WriteFile(ctx, ref, file, strings.NewReader("hello\n")))
	_ = demo.Must(c.ListFiles(ctx, ref, "/workspace"))
	demo.Check(c.DeleteFile(ctx, ref, file, false))
}

func Example_access() {
	ctx, c, ref := munitoExample()

	_ = demo.Must(c.ListPorts(ctx, ref))
	_ = demo.Must(c.GetPort(ctx, ref, 8080))
	_ = demo.Must(c.SetPort(ctx, ref, 8080, true))
	_ = demo.Must(c.SignPortURL(ctx, ref, 8080, 600))
	_ = demo.Must(c.GetSSH(ctx, ref))
	_ = demo.Must(c.CreateSSHAccess(ctx, ref, 600))
	_ = demo.Must(c.SetSSHKeys(ctx, ref, []string{"ssh-ed25519 example"}))
}

func Example_recovery() {
	ctx, c, ref := munitoExample()

	paused := demo.Must(c.Pause(ctx, ref))
	_ = demo.Must(c.Resume(ctx, paused, munito.ResumeOptions{TimeoutSeconds: 300}))
	_ = demo.Must(c.Fork(ctx, ref, munito.ForkOptions{Count: 2, Persistent: new(true), Memory: new(false)}))
	_ = demo.Must(c.SetTimeout(ctx, ref, 600))
}

func Example_resources() {
	ctx, c, ref := munitoExample()

	_ = demo.Must(c.ListSandboxes(ctx, munito.SandboxListOptions{Status: "running", Limit: 10}))
	_ = demo.Must(c.GetSandbox(ctx, ref))

	network := demo.Must(c.CreateNetwork(ctx, "example-network"))
	_ = demo.Must(c.ListNetworks(ctx))
	_ = demo.Must(c.GetNetwork(ctx, network.ID))
	_ = demo.Must(c.JoinNetwork(ctx, ref, network.ID))
	_ = demo.Must(c.LeaveNetwork(ctx, ref, network.ID))
	demo.Check(c.DeleteNetwork(ctx, network.ID))

	options := munito.TemplateOptions{Name: "example-template", Image: "ghcr.io/example/image:latest"}
	_ = demo.Must(c.DeployTemplate(ctx, options))
	_ = demo.Must(c.CreateTemplate(ctx, munito.CreateTemplateOptions(options)))
	_ = demo.Must(c.ListTemplates(ctx))
	_ = demo.Must(c.GetTemplate(ctx, options.Name))
	demo.Check(c.DeleteTemplate(ctx, options.Name))
}

func munitoExample() (context.Context, *munito.Client, sandbox.SandboxRef) {
	client := demo.Must(newClient(nil))
	return context.Background(), client, sandbox.SandboxRef{Provider: munito.Provider, ID: "example-sandbox"}
}

func TestProviderExamples(t *testing.T) { demo.CheckExamples(t, (*munito.Client)(nil)) }

func Example_recoverRequest() {
	ctx, c, _ := munitoExample()
	id := demo.Name()
	ref, err := c.CreateAgent(ctx, id)
	if err != nil && ref.ID == "" {
		ref = demo.Must(c.ResolveRequest(ctx, id))
	}
	_ = ref
}
