package agent

import (
	"context"
	"testing"
	"time"

	runner "github.com/kelindar/enclave/internal/agent"
	"github.com/stretchr/testify/require"
)

func TestCredential(t *testing.T) {
	deadline := time.Now().Add(time.Hour)
	value := "first"
	auth := Credential{External: true, Token: func(context.Context) (string, time.Time, error) { return value, deadline, nil }}.binding()
	require.Equal(t, runner.External, auth.Delivery)
	first, err := auth.Source.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, "first", first.Value)
	value = "rotated"
	next, err := auth.Source.Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, value, next.Value)
	require.Equal(t, deadline, next.ExpiresAt)
	require.Nil(t, Credential{}.binding().Source)
}
