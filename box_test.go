package enclave

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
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

func TestSandboxIdleTimeout(t *testing.T) {
	ctx := t.Context()
	var received time.Duration
	p := new(boxProvider)
	source := driver.Configure(p, nil, func(_ context.Context, opts driver.CreateOptions) (Ref, error) {
		received = opts.IdleTimeout
		return Ref{ID: opts.RequestID}, p.err
	})
	timeout := WithSandboxIdleTimeout(20 * time.Minute)
	box, err := Create(ctx, source, WithName("demo"), timeout)
	require.NoError(t, err)
	assert.Equal(t, "demo", box.Ref().ID)
	assert.Equal(t, 20*time.Minute, received)
	_, err = Open(ctx, source, box.Ref(), timeout)
	assert.ErrorIs(t, err, driver.ErrInvalid)
	_, err = Create(ctx, source, WithSandboxIdleTimeout(-1))
	assert.ErrorIs(t, err, driver.ErrInvalid)

	p.err = driver.ErrTemporary
	box, err = Create(ctx, source, timeout)
	require.ErrorIs(t, err, driver.ErrTemporary)
	require.NotNil(t, box)
	assert.NotEmpty(t, box.Ref().ID)
	assert.NoError(t, box.Close())
	assert.Empty(t, p.deleted)
}

func TestIdleFallback(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	source := driver.Configure(new(boxProvider), nil, func(ctx context.Context, opts driver.CreateOptions) (Ref, error) {
		opts.WarnIdleTimeout(ctx)
		return Ref{ID: opts.RequestID}, nil
	})
	for _, d := range []time.Duration{0, time.Minute} {
		box, err := Create(t.Context(), source, WithName("demo"), WithSandboxIdleTimeout(d))
		require.NoError(t, err)
		assert.Equal(t, "demo", box.Ref().ID)
		assert.Equal(t, d > 0, logs.Len() > 0)
	}
	assert.Equal(t, 1, bytes.Count(logs.Bytes(), []byte("level=WARN")))
}

func TestSandbox(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{Provider: "test", ID: "box"}}
	box, err := Create(ctx, driver.Configure(p, nil, nil))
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
	partial, err := Create(ctx, driver.Configure(p, nil, nil))
	require.ErrorIs(t, err, driver.ErrUnknown)
	require.Equal(t, p.ref, partial.Ref())
	p.deleted = Ref{}
	require.NoError(t, partial.Close())
	require.Zero(t, p.deleted)
	_, err = Open(ctx, driver.Configure(p, nil, nil), p.ref)
	require.ErrorIs(t, err, driver.ErrUnknown)
}

func TestSandboxRun(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{ID: "box"}}
	box, err := Create(ctx, driver.Configure(p, nil, nil))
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
	box, err := Create(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	result, err := box.Exec(ctx, Command{Argv: []string{"sh", "-c", "exit 7"}, Stdout: &stdout, Stderr: &stderr})
	require.NoError(t, err)
	require.Equal(t, 7, *result.ExitCode)
	require.Equal(t, []string{"sh", "-c", "exit 7"}, p.command.Argv)
	require.Equal(t, "output", stdout.String())
	require.Equal(t, "diagnostic", stderr.String())
	stderr.Reset()
	_, err = box.Exec(ctx, Command{Argv: []string{"test"}, Stderr: &stderr})
	require.NoError(t, err)
	require.Equal(t, "diagnostic", stderr.String())
}

func TestSandboxOptions(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{ID: "saved"}}
	source := driver.Configure(p, nil, func(_ context.Context, opts driver.CreateOptions) (Ref, error) {
		require.Equal(t, "saved", opts.RequestID)
		return p.ref, nil
	})
	for _, opts := range [][]Option{{WithName("")}, {WithName("one"), WithName("two")}, {nil}} {
		_, err := Create(ctx, source, opts...)
		require.ErrorIs(t, err, driver.ErrInvalid)
	}
	_, err := Open(ctx, source, p.ref, WithName("other"))
	require.ErrorIs(t, err, driver.ErrInvalid)

	box, err := Create(ctx, source, WithName("saved"))
	require.NoError(t, err)
	require.NoError(t, box.Close())
	restored, err := Open(ctx, source, box.Ref())
	require.NoError(t, err)
	require.NoError(t, restored.Close())
	require.Zero(t, p.deleted)
	require.NoError(t, restored.Delete(ctx))
	require.Equal(t, p.ref, p.deleted)
}

func TestClosePolicy(t *testing.T) {
	ctx := t.Context()
	p := &boxProvider{ref: Ref{ID: "test"}}
	source := driver.Configure(p, nil, nil)
	calls := 0
	p.onDelete = func(context.Context) error { calls++; return nil }
	box, err := Create(ctx, source, WithDeleteOnClose(false))
	require.NoError(t, err)
	require.NoError(t, box.Close())
	require.Zero(t, calls)

	box, err = Create(ctx, source, WithDeleteOnClose(true), WithName("test"))
	require.NoError(t, err)
	require.NoError(t, box.Close())
	require.Equal(t, 1, calls)

	box, err = Open(ctx, source, p.ref, WithDeleteOnClose(true))
	require.NoError(t, err)
	require.NoError(t, box.Close())
	require.Equal(t, 2, calls)

	box, err = Create(ctx, source)
	require.NoError(t, err)
	require.NoError(t, box.Delete(ctx))
	require.NoError(t, box.Close())
	require.Equal(t, 3, calls)
}

func TestConcurrentClose(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &boxProvider{ref: Ref{ID: "temp"}}
	box, err := Create(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	cancel()

	calls := 0
	p.onDelete = func(cleanup context.Context) error {
		calls++
		if cleanup.Err() != nil {
			t.Error("cleanup was canceled")
		}
		deadline, ok := cleanup.Deadline()
		if !ok || time.Until(deadline) < 29*time.Second || time.Until(deadline) > 30*time.Second {
			t.Errorf("unexpected cleanup deadline %v", deadline)
		}
		return driver.ErrAuth
	}
	var closer io.Closer = box
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := closer.Close(); err != driver.ErrAuth {
				t.Errorf("Close returned %v", err)
			}
		})
	}
	wg.Wait()
	require.Equal(t, 1, calls)
	require.Equal(t, p.ref, p.deleted)
}

type failedReader struct{ *boxProvider }

func (failedReader) ReadFile(context.Context, Ref, string, io.Writer) error {
	return io.ErrUnexpectedEOF
}
func TestHandleErrors(t *testing.T) {
	ctx := t.Context()
	ref := Ref{ID: "test"}
	broken := driver.Configure(nil, driver.ErrAuth, nil)
	for name, tc := range map[string]struct {
		p    Provider
		ref  Ref
		opts []Option
		want error
	}{
		"bad options":  {broken, ref, []Option{nil}, driver.ErrInvalid},
		"unconfigured": {broken, ref, nil, driver.ErrAuth},
		"missing ID":   {Provider{}, Ref{}, nil, driver.ErrInvalid},
		"name on open": {broken, ref, []Option{WithName("box")}, driver.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			box, err := Open(ctx, tc.p, tc.ref, tc.opts...)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, box)
		})
	}
	_, err := Create(ctx, broken)
	require.ErrorIs(t, err, driver.ErrAuth)
	p := &boxProvider{err: driver.ErrTemporary}
	b, err := Create(ctx, driver.Configure(p, nil, nil))
	require.ErrorIs(t, err, driver.ErrTemporary)
	require.Nil(t, b)
	p.err = nil
	b, err = Open(ctx, driver.Configure(failedReader{p}, nil, nil), ref, WithDeleteOnClose(false))
	require.NoError(t, err)
	_, err = b.Read(ctx, "file")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestTemplateSelection(t *testing.T) {
	ctx := t.Context()
	p := new(boxProvider)
	source := driver.Configure(p, nil, nil)
	template := WithTemplate(driver.NewTemplate("local", "", "fixture"))
	_, err := Create(ctx, source, WithTemplate(Template{}))
	assert.ErrorIs(t, err, driver.ErrInvalid)
	_, err = Create(ctx, source, template)
	assert.ErrorIs(t, err, driver.ErrUnsupported)
	_, err = Open(ctx, source, Ref{ID: "existing"}, template)
	assert.ErrorIs(t, err, driver.ErrInvalid)

	source = driver.Configure(p, nil, func(_ context.Context, opts driver.CreateOptions) (Ref, error) {
		_, selected, err := opts.Select("local", Template{})
		if err != nil {
			return Ref{}, err
		}
		assert.Equal(t, time.Minute, opts.IdleTimeout)
		return Ref{ID: selected, Name: opts.RequestID}, nil
	})
	_, err = Create(ctx, source, WithTemplate(driver.NewTemplate("other", "", "fixture")))
	assert.ErrorIs(t, err, driver.ErrInvalid)
	box, err := Create(ctx, source, template, WithName("named"), WithSandboxIdleTimeout(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, Ref{ID: "fixture", Name: "named"}, box.Ref())
	assert.NoError(t, box.Close())
}
