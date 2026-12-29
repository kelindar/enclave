package execwire

import (
	"errors"
	"io"
	"strings"
	"testing"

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
