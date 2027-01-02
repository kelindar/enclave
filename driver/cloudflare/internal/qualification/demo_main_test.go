package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bridge must advertise the operations used in each example.
func Example_lifecycle() {
	ctx := context.Background()
	c := bridge()
	fmt.Println(demo.Must(c.Capabilities(ctx)))
	ref, err := c.Create(ctx, sandbox.CreateOptions{RequestID: demo.Name(), IdleTimeout: 20 * time.Minute})
	if err != nil {
		fmt.Println(ref, err)
		return
	}
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
	demo.Check(c.Stop(ctx, ref))
	demo.Check(c.Start(ctx, ref))
	demo.Check(c.Stop(ctx, ref))
	demo.Check(c.StartWithOptions(ctx, ref, cloudflare.StartOptions{NetworkProfile: "restricted"}))
	demo.Check(c.SetInactivityTimeout(ctx, ref, time.Minute))
	snapshot := demo.Must(c.Snapshot(ctx, ref, "before-changes"))
	demo.Check(c.Stop(ctx, ref))
	demo.Check(c.Restore(ctx, ref, snapshot.ID))
	fmt.Println(demo.Must(c.PreviewURL(ctx, ref, 8080)))
}

func Example_outboundHeaders() {
	ctx := context.Background()
	c := bridge()
	ref := demo.Must(c.CreateWithHeaders(ctx, sandbox.CreateOptions{RequestID: demo.Name()}, map[string]map[string]string{
		"gateway.example": {"Authorization": "Bearer example-token"},
	}))
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
	demo.Check(c.UpdateHeaders(ctx, ref, map[string]map[string]string{"gateway.example": {"Authorization": "Bearer replacement-token"}}))
}

func Example_files() {
	ctx, c, ref := existing()
	const dir = "/tmp/enclave-example"
	opts := cloudflare.FileOptions{}
	demo.Check(c.Mkdir(ctx, ref, dir, false, opts))
	defer func() { demo.Check(c.Remove(ctx, ref, dir, true, false, opts)) }()
	demo.Check(c.WriteFile(ctx, ref, dir+"/hello.txt", strings.NewReader("hello\n")))
	fmt.Println(demo.Must(c.Stat(ctx, ref, dir+"/hello.txt", opts)))
	fmt.Println(demo.Must(c.Lstat(ctx, ref, dir+"/hello.txt", opts)))
	demo.Check(c.Rename(ctx, ref, dir+"/hello.txt", dir+"/greeting.txt", opts))
	fmt.Println(demo.Must(c.ReadDirectory(ctx, ref, dir, opts)))
}

func Example_storage() {
	ctx, c, ref := existing()
	const mountPath = "/mnt/example"
	demo.Check(c.Mount(ctx, ref, cloudflare.MountOptions{Path: mountPath, Source: "example-storage", ReadOnly: true}))
	fmt.Println(demo.Must(c.InspectMount(ctx, ref, mountPath)))
	demo.Check(c.Unmount(ctx, ref, mountPath))

	backup := demo.Must(c.BackupDirectory(ctx, ref, cloudflare.BackupOptions{Directory: "/tmp/example", Storage: "example-storage"}))
	defer func() { demo.Check(c.DeleteBackup(ctx, ref, backup.ID)) }()
	demo.Check(c.RestoreDirectory(ctx, ref, backup.ID, "/tmp/restored"))
}

func Example_commands() {
	ctx, c, ref := existing()
	cmd := sandbox.Command{Argv: []string{"printf", "hello\n"}}
	demo.Must(c.ExecStream(ctx, ref, cmd, os.Stdout, os.Stderr))
	job := demo.Must(c.StartCommand(ctx, ref, sandbox.Command{Argv: []string{"sleep", "30"}}))
	fmt.Println(demo.Must(c.CommandStatus(ctx, job)))
	demo.Check(c.ReadCommandOutput(ctx, job, "stdout", 0, os.Stdout))
	demo.Check(c.CancelCommand(ctx, job))
}

func Example_terminals() {
	ctx, c, ref := existing()
	shell := sandbox.Command{Argv: []string{"sh"}}
	term := demo.Must(c.OpenTerminal(ctx, ref, shell))
	demo.Check(term.Close())

	// Use a caller-generated ID when planning to attach later.
	named := demo.Must(c.OpenTerminalWithRef(ctx, sandbox.CommandRef{Sandbox: ref, ID: "example-terminal"}, shell))
	demo.Check(named.Resize(100, 30))
	demo.Must(named.Write([]byte("echo ready\n")))
	id := named.Ref()
	demo.Check(named.Close())
	attached := demo.Must(c.AttachTerminal(ctx, id))
	defer func() { demo.Check(attached.Close()) }()
	demo.Must(attached.Write([]byte("exit\n")))
	demo.Must(io.Copy(os.Stdout, attached))
	fmt.Println(attached.ExitCode())
}

func existing() (context.Context, *cloudflare.Client, sandbox.SandboxRef) {
	c := bridge()
	return context.Background(), c, sandbox.SandboxRef{Provider: "cloudflare", ID: "example-unique-id"}
}

func bridge() *cloudflare.Client { return demo.Must(newClient(nil)) }

func TestProviderExamples(t *testing.T) { demo.CheckExamples(t, (*cloudflare.Client)(nil)) }

func TestBridgeConfig(t *testing.T) {
	t.Setenv("ENCLAVE_CLOUDFLARE_URL", "https://bridge.example")
	t.Setenv("ENCLAVE_CLOUDFLARE_TOKEN", "fixture")
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "bridge.example", r.URL.Host)
		assert.Equal(t, "Bearer fixture", r.Header.Get("Authorization"))
		assert.NoError(t, json.NewEncoder(w).Encode(cloudflare.Capabilities{Version: 1}))
	})
	c, err := newClient(nil)
	require.NoError(t, err)
	caps, err := c.Capabilities(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, caps.Version)
}
