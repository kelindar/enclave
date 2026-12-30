package sprites_test

import (
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/stretchr/testify/require"
)

func TestInvalidName(t *testing.T) {
	_, err := enclave.New(t.Context(), sprites.New("fixture"), "invalid/name")
	require.Equal(t, "invalid", err.(*enclave.Error).Category())
}
