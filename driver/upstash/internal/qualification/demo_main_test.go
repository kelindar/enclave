package main

import (
	"context"
	"io"
	"os"
	"testing"

	"github.com/kelindar/enclave/driver/upstash/internal/upstash"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These examples are compile-checked API recipes. They intentionally have no
// Output block, so running go test does not contact Upstash.
func Example_upstash_files() {
	ctx, c, ref := upstashExample()
	_ = demo.Must(c.ListFiles(ctx, ref, "/workspace/home"))
	_ = demo.Must(c.StatFile(ctx, ref, "hello.txt", true))
	demo.Check(c.Mkdir(ctx, ref, "tmp", true))
	demo.Check(c.RenameFile(ctx, ref, "tmp/old", "tmp/new"))
	demo.Check(c.RemoveFile(ctx, ref, "tmp", true))
	demo.Check(c.UpdateNetworkPolicy(ctx, ref, upstash.NetworkPolicy{Mode: "deny-all"}))
	demo.Check(c.WriteBase64File(ctx, ref, "blob", io.LimitReader(os.Stdin, 1<<20)))
	demo.Check(c.ReadBase64File(ctx, ref, "blob", io.Discard))
}

func Example_upstash_snapshots() {
	ctx, c, ref := upstashExample()
	snapshot := demo.Must(c.CreateSnapshot(ctx, ref, "before-change"))
	_ = demo.Must(c.ListSnapshots(ctx, ref))
	restored := demo.Must(c.CreateFromSnapshot(ctx, snapshot.ID, upstash.RestoreOptions{
		NetworkPolicy: &upstash.NetworkPolicy{Mode: "deny-all"},
	}))
	demo.Check(c.Delete(ctx, restored))
	demo.Check(c.DeleteSnapshot(ctx, ref, snapshot.ID))
}

func Example_upstash_nativeExecutionAndTerminal() {
	ctx, c, _ := upstashExample()
	ref := demo.Must(c.Create(ctx, sandbox.CreateOptions{}))
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
	demo.Must(demo.WaitForProvisioning(ctx, c, ref))
	cmd := sandbox.Command{Argv: []string{"printf", "hello"}}
	demo.Must(c.ExecStream(ctx, ref, cmd, io.Discard, io.Discard))
	term := demo.Must(c.OpenTerminal(ctx, ref, sandbox.Command{Argv: []string{"sh"}}))
	defer func() { demo.Check(term.Close()) }()
	demo.Check(term.Resize(100, 30))
	demo.Must(term.Write([]byte("echo ready; exit\n")))
	demo.Must(io.Copy(os.Stdout, term))
	_, _ = term.ExitCode()
	demo.Must(c.ListBoxes(ctx, ""))
	if ref.Name != "" {
		demo.Must(c.ResolveName(ctx, ref.Name))
	}
	demo.Check(c.Pause(ctx, ref))
	demo.Check(c.Resume(ctx, ref))
}

func upstashExample() (context.Context, *upstash.Client, sandbox.SandboxRef) {
	client := demo.Must(newClient(nil))
	return context.Background(), client, sandbox.SandboxRef{Provider: upstash.Provider, ID: "example-box"}
}

func Example_upstash_attachedHeaders() {
	ctx, c, _ := upstashExample()
	ref := demo.Must(c.CreateWithHeaders(ctx, sandbox.CreateOptions{}, map[string]map[string]string{
		"gateway.example": {"Authorization": "Bearer example-token"},
	}))
	defer func() { demo.Check(c.Delete(ctx, ref)) }()
}

func TestProviderExamples(t *testing.T) { demo.CheckExamples(t, (*upstash.Client)(nil)) }

func TestConfiguration(t *testing.T) {
	t.Setenv("UPSTASH_BOX_BASE_URL", "https://box.example")
	t.Setenv("UPSTASH_BOX_API_KEY", "test")
	client, err := newClient(nil)
	require.NoError(t, err)
	assert.NotNil(t, client)
	t.Setenv("UPSTASH_BOX_API_KEY", "")
	_, err = newClient(nil)
	assert.ErrorIs(t, err, sandbox.ErrAuth)
}
