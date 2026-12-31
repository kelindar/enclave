package enclave

import (
	"bytes"
	"context"
	"io"
	"testing"

	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakePTY struct {
	bytes.Buffer
	resized, closed bool
}

func (t *fakePTY) Close() error                   { t.closed = true; return nil }
func (t *fakePTY) Resize(cols, rows uint16) error { t.resized = cols == 80 && rows == 24; return nil }
func (t *fakePTY) ExitCode() (int, bool)          { return 7, t.Len() == 0 }
func (t *fakePTY) Ref() driver.CommandRef         { return driver.CommandRef{ID: "pty"} }

func TestTerminal(t *testing.T) {
	term := &fakePTY{}
	p, err := terminal(term, nil)
	require.NoError(t, err)
	require.Equal(t, "pty", p.ID())
	require.NoError(t, p.Resize(80, 24))
	require.True(t, term.resized)
	_, err = p.Stdin.Write([]byte("echo"))
	require.NoError(t, err)
	_, err = p.Wait()
	require.ErrorIs(t, err, driver.ErrUnknown)
	var out bytes.Buffer
	_, err = out.ReadFrom(p.Stdout)
	require.NoError(t, err)
	require.Equal(t, "echo", out.String())
	result, err := p.Wait()
	require.NoError(t, err)
	require.Equal(t, 7, *result.ExitCode)
	require.NoError(t, p.Close())
	require.True(t, term.closed)
}

type interactive struct {
	*boxProvider
	pty *fakePTY
}
type pipes struct{ driver.Process }

func (pipes) Stdin() io.WriteCloser { return &fakePTY{} }
func (pipes) Stdout() io.Reader     { return bytes.NewBufferString("out") }
func (pipes) Stderr() io.Reader     { return bytes.NewBufferString("err") }
func (pipes) Wait() (Result, error) { return Result{ExitCode: new(0)}, nil }
func (pipes) Close() error          { return nil }

type namedPipes struct {
	pipes
	id string
}

func (p namedPipes) SessionID() string { return p.id }
func (p interactive) OpenProcess(context.Context, Ref, driver.Command) (driver.Process, error) {
	return pipes{}, p.err
}
func (p interactive) AttachProcess(_ context.Context, r driver.CommandRef) (driver.Process, error) {
	return namedPipes{id: r.ID}, p.err
}
func (p interactive) OpenTerminal(context.Context, Ref, driver.Command) (driver.Terminal, error) {
	return p.pty, p.err
}
func (p interactive) AttachTerminal(context.Context, driver.CommandRef) (driver.Terminal, error) {
	return p.pty, p.err
}

func TestProcessAccess(t *testing.T) {
	ctx := t.Context()
	p := interactive{&boxProvider{ref: Ref{ID: "sandbox"}}, new(fakePTY)}
	box, err := Create(ctx, driver.Configure(p, nil, nil))
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		open func() (*Process, error)
		id   string
	}{
		"start":    {func() (*Process, error) { return box.Start(ctx, Command{}) }, ""},
		"attach":   {func() (*Process, error) { return box.Attach(ctx, "attached") }, "attached"},
		"terminal": {func() (*Process, error) { return box.Terminal(ctx, Command{}) }, "pty"},
		"reattach": {func() (*Process, error) { return box.AttachTerminal(ctx, "pty") }, "pty"},
	} {
		t.Run(name, func(t *testing.T) {
			p.err = nil
			stream, err := tc.open()
			require.NoError(t, err)
			assert.Equal(t, tc.id, stream.ID())
			_, err = stream.Wait()
			require.NoError(t, err)
			require.NoError(t, stream.Close())
			p.err = driver.ErrNotFound
			stream, err = tc.open()
			assert.Nil(t, stream)
			assert.ErrorIs(t, err, driver.ErrNotFound)
		})
	}
}

func TestProcessLimits(t *testing.T) {
	ctx := t.Context()
	box, err := Create(ctx, driver.Configure(&boxProvider{}, nil, nil))
	require.NoError(t, err)
	for _, cmd := range []Command{{Stdout: io.Discard}, {Stderr: io.Discard}} {
		_, err = box.Start(ctx, cmd)
		assert.ErrorIs(t, err, driver.ErrInvalid)
		_, err = box.Terminal(ctx, cmd)
		assert.ErrorIs(t, err, driver.ErrInvalid)
	}
	_, err = box.Attach(ctx, "id")
	assert.ErrorIs(t, err, driver.ErrUnsupported)
	_, err = box.AttachTerminal(ctx, "id")
	assert.ErrorIs(t, err, driver.ErrUnsupported)
	proc, err := process(pipes{}, nil)
	require.NoError(t, err)
	assert.ErrorIs(t, proc.Resize(80, 24), driver.ErrUnsupported)
}
