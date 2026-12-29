package sandbox

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

type boxProvider struct {
	Provider
	ref     SandboxRef
	result  Result
	command Command
	file    bytes.Buffer
	deleted SandboxRef
	err     error
}

func (p *boxProvider) Create(context.Context, CreateOptions) (SandboxRef, error) { return p.ref, p.err }
func (p *boxProvider) Status(context.Context, SandboxRef) (Status, error)        { return Status{}, p.err }
func (p *boxProvider) Delete(_ context.Context, ref SandboxRef) error            { p.deleted = ref; return nil }
func (p *boxProvider) Exec(_ context.Context, _ SandboxRef, cmd Command) (Result, error) {
	p.command = cmd
	return p.result, p.err
}
func (p *boxProvider) ReadFile(_ context.Context, _ SandboxRef, _ string, w io.Writer) error {
	_, err := p.file.WriteTo(w)
	return err
}
func (p *boxProvider) WriteFile(_ context.Context, _ SandboxRef, _ string, r io.Reader) error {
	_, err := p.file.ReadFrom(r)
	return err
}

func TestSandbox(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: SandboxRef{Provider: "test", ID: "box"}}
	box, err := New(ctx, p, CreateOptions{})
	require.NoError(t, err)
	require.Equal(t, p.ref, box.Ref())
	require.NoError(t, box.Write(ctx, "file", []byte("saved")))
	restored, err := Open(ctx, p, box.Ref())
	require.NoError(t, err)
	data, err := restored.Read(ctx, "file")
	require.NoError(t, err)
	require.Equal(t, "saved", string(data))
	require.ErrorIs(t, box.Stream(ctx, "true", io.Discard, io.Discard), ErrUnsupported)
	require.Zero(t, p.deleted)
	require.NoError(t, restored.Delete(ctx))
	require.Equal(t, p.ref, p.deleted)
	p.err = ErrUnknown
	partial, err := New(ctx, p, CreateOptions{})
	require.ErrorIs(t, err, ErrUnknown)
	require.Equal(t, p.ref, partial.Ref())
	_, err = Open(ctx, p, p.ref)
	require.ErrorIs(t, err, ErrUnknown)
}

func TestSandboxRun(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: SandboxRef{ID: "box"}}
	box, err := New(ctx, p, CreateOptions{})
	require.NoError(t, err)
	p.result = Result{Stdout: []byte("output"), ExitCode: new(int)}
	out, err := box.Run(ctx, "echo output")
	require.NoError(t, err)
	require.Equal(t, "output", string(out))
	require.Equal(t, []string{"sh", "-c", "echo output"}, p.command.Argv)
	p.result.StdoutTruncated = true
	_, err = box.Run(ctx, "echo output")
	require.ErrorIs(t, err, io.ErrShortBuffer)
	p.result.StdoutTruncated = false
	*p.result.ExitCode = 7
	_, err = box.Run(ctx, "exit 7")
	require.ErrorContains(t, err, "status 7")
	p.result.ExitCode = nil
	_, err = box.Run(ctx, "true")
	require.ErrorIs(t, err, ErrUnknown)
	p.err = context.Canceled
	_, err = box.Run(ctx, "true")
	require.ErrorIs(t, err, context.Canceled)
}

type streamingProvider struct{ *boxProvider }

func (p streamingProvider) ExecStream(ctx context.Context, ref SandboxRef, cmd Command, stdout, stderr io.Writer) (Result, error) {
	if _, err := io.WriteString(stdout, "output"); err != nil {
		return Result{}, err
	}
	if _, err := io.WriteString(stderr, "diagnostic"); err != nil {
		return Result{}, err
	}
	return p.Exec(ctx, ref, cmd)
}

func TestSandboxStream(t *testing.T) {
	ctx := t.Context()
	p := streamingProvider{&boxProvider{ref: SandboxRef{ID: "box"}, result: Result{ExitCode: new(7)}}}
	box, err := New(ctx, p, CreateOptions{})
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	err = box.Stream(ctx, "exit 7", &stdout, &stderr)
	require.ErrorContains(t, err, "status 7")
	require.Equal(t, []string{"sh", "-c", "exit 7"}, p.command.Argv)
	require.Equal(t, "output", stdout.String())
	require.Equal(t, "diagnostic", stderr.String())
}
