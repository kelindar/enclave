package execwire

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTerminalIO(t *testing.T) {
	t.Run("read until a confirmed exit", func(t *testing.T) {
		exit, reads := 7, 0
		terminal := NewTerminal(nil, func() (io.Reader, *int, error) {
			reads++
			if reads == 1 {
				return strings.NewReader("ready"), nil, nil
			}
			return nil, &exit, nil
		}, nil, "", 64<<10)
		result, err := io.ReadAll(terminal)
		require.NoError(t, err)
		assert.Equal(t, "ready", string(result))
		code, known := terminal.ExitCode()
		assert.True(t, known)
		assert.Equal(t, exit, code)
	})
	t.Run("report bytes sent before failure", func(t *testing.T) {
		failure := errors.New("socket closed")
		terminal := NewTerminal(nil, nil, func(chunk []byte) error {
			if len(chunk) < 64<<10 {
				return failure
			}
			return nil
		}, "", 64<<10)
		written, err := terminal.Write(make([]byte, (64<<10)+1))
		assert.Equal(t, 64<<10, written)
		assert.ErrorIs(t, err, failure)
	})
}

func TestTerminalEdges(t *testing.T) {
	next := func() (io.Reader, *int, error) { return nil, nil, io.ErrUnexpectedEOF }
	raw := NewTerminal(nil, next, nil, "resize", 16)
	term, err := AsTerminal(raw, nil)
	require.NoError(t, err)
	_, err = term.Read(nil)
	require.NoError(t, err)
	_, err = term.Read(make([]byte, 2))
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Error(t, term.Resize(0, 24))
	assert.Error(t, term.Resize(80, 0))
	_, ok := term.ExitCode()
	assert.False(t, ok)
	raw.pending = iotest.DataErrReader(strings.NewReader("hi"))
	n, err := term.Read(make([]byte, 3))
	assert.NoError(t, err)
	assert.Equal(t, 2, n)
	raw.exit.Store(new(7))
	_, err = term.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.EOF)
	term, err = AsTerminal(raw, io.ErrClosedPipe)
	assert.Nil(t, term)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
}
