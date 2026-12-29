package enclave

import (
	"bytes"
	"testing"

	driver "github.com/kelindar/enclave/internal/driver"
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
