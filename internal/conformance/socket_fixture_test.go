package conformance_test

import (
	"context"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/require"
)

func TestCanceledDial(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dial := conformance.FailSocketWrite(1)
	conn, err := dial.NetDialContext(ctx, "tcp", "127.0.0.1:0")
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, conn)
}
