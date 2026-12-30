package sprites_test

import (
	"testing"

	"github.com/kelindar/enclave/driver/sprites"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestInvalidName(t *testing.T) {
	_, err := driver.Create(t.Context(), sprites.New("fixture"), "invalid/name")
	require.Equal(t, "invalid", err.(*driver.Error).Category())
}
