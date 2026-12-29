package sprites_test

import (
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/sprites"
	"github.com/stretchr/testify/require"
)

func TestInvalidName(t *testing.T) {
	_, err := enclave.Create(t.Context(), sprites.New("fixture"), "invalid/name")
	require.ErrorIs(t, err, enclave.ErrInvalid)
}
