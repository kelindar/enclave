package enclave

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type boxProvider struct {
	driver.Driver
	ref      Ref
	result   Result
	command  driver.Command
	file     bytes.Buffer
	deleted  Ref
	onDelete func(context.Context) error
	err      error
}

func (p *boxProvider) Create(context.Context, driver.CreateOptions) (Ref, error) { return p.ref, p.err }
func (p *boxProvider) Status(context.Context, Ref) (Status, error)               { return Status{}, p.err }
func (p *boxProvider) Delete(ctx context.Context, ref Ref) error {
	p.deleted = ref
	if p.onDelete != nil {
		return p.onDelete(ctx)
	}
	return nil
}
func (p *boxProvider) Exec(_ context.Context, _ Ref, cmd driver.Command) (Result, error) {
	p.command = cmd
	return p.result, p.err
}
func (p *boxProvider) ReadFile(_ context.Context, _ Ref, _ string, w io.Writer) error {
	_, err := p.file.WriteTo(w)
	return err
}
func (p *boxProvider) WriteFile(_ context.Context, _ Ref, _ string, r io.Reader) error {
	_, err := p.file.ReadFrom(r)
	return err
}

func TestSandbox(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{Provider: "test", ID: "box"}}
	box, err := New(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	require.Equal(t, p.ref, box.Ref())
	require.NoError(t, box.Write(ctx, "file", []byte("saved")))
	restored, err := Open(ctx, driver.Configure(p, nil, nil), box.Ref())
	require.NoError(t, err)
	data, err := restored.Read(ctx, "file")
	require.NoError(t, err)
	require.Equal(t, "saved", string(data))
	_, err = box.Terminal(ctx, Command{Argv: []string{"true"}})
	require.ErrorIs(t, err, driver.ErrUnsupported)
	require.Zero(t, p.deleted)
	require.NoError(t, restored.Delete(ctx))
	require.Equal(t, p.ref, p.deleted)
	p.err = driver.ErrUnknown
	partial, err := New(ctx, driver.Configure(p, nil, nil))
	require.ErrorIs(t, err, driver.ErrUnknown)
	require.Equal(t, p.ref, partial.Ref())
	_, err = Open(ctx, driver.Configure(p, nil, nil), p.ref)
	require.ErrorIs(t, err, driver.ErrUnknown)
}

func TestSandboxRun(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{ID: "box"}}
	box, err := New(ctx, driver.Configure(p, nil, nil))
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
	require.ErrorIs(t, err, driver.ErrUnknown)
	p.err = context.Canceled
	_, err = box.Run(ctx, "true")
	require.ErrorIs(t, err, context.Canceled)
}

type streamingProvider struct{ *boxProvider }

func (p streamingProvider) ExecStream(ctx context.Context, ref Ref, cmd driver.Command, stdout, stderr io.Writer) (Result, error) {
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
	p := streamingProvider{&boxProvider{ref: Ref{ID: "box"}, result: Result{ExitCode: new(7)}}}
	box, err := New(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	result, err := box.Exec(ctx, Command{Argv: []string{"sh", "-c", "exit 7"}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Equal(t, 7, *result.ExitCode)
	require.Equal(t, []string{"sh", "-c", "exit 7"}, p.command.Argv)
	require.Equal(t, "output", stdout.String())
	require.Equal(t, "diagnostic", stderr.String())
}

func TestCreationName(t *testing.T) {
	p := driver.Configure(&boxProvider{}, nil, func(_ context.Context, name string) (Ref, error) {
		require.Equal(t, "saved", name)
		return Ref{ID: name}, nil
	})
	_, err := New(t.Context(), p, "saved")
	require.NoError(t, err)
	for _, names := range [][]string{{""}, {"one", "two"}} {
		_, err := New(t.Context(), p, names...)
		var failure *Error
		require.ErrorAs(t, err, &failure)
		require.Equal(t, "invalid", failure.Category())
		require.Equal(t, "not_dispatched", string(failure.Outcome))
	}
}

func TestSandboxCleanup(t *testing.T) {
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "trace"))
	defer cancel()
	p := &boxProvider{ref: Ref{ID: "temp"}}
	box, err := New(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	p.onDelete = func(cleanup context.Context) error {
		require.NoError(t, cleanup.Err())
		require.Equal(t, "trace", cleanup.Value(key{}))
		deadline, ok := cleanup.Deadline()
		require.True(t, ok)
		require.WithinDuration(t, time.Now().Add(30*time.Second), deadline, time.Second)
		return driver.ErrAuth
	}
	err = func() (err error) {
		defer box.Cleanup(ctx, &err)
		cancel()
		return ctx.Err()
	}()
	require.Equal(t, p.ref, p.deleted)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, driver.ErrAuth)
}
