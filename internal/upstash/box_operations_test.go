package upstash

import (
	"context"
	"io"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveLostCreate(t *testing.T) {
	const name = "non-reused-enclave-test-name"
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box", JSON: `{"name":"` + name + `"}`, Err: io.ErrUnexpectedEOF},
		conformance.Exchange{Request: "GET /v2/box/" + name, Response: `{"id":"box_1","name":"` + name + `","status":"idle"}`},
	)

	_, err := client.CreateWithOptions(t.Context(), CreateOptions{Name: name})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	ref, err := client.ResolveName(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, "box_1", ref.ID)
}

func TestPolicyValidation(t *testing.T) {
	client := boxRoutes(t)
	policy := NetworkPolicy{Mode: "allow-all", DeniedCIDRs: []string{"0.0.0.0/0"}}
	_, err := client.CreateFromSnapshot(context.Background(), "snapshot", RestoreOptions{NetworkPolicy: &policy})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.Equal(t, sandbox.Running, statusFor("idle").State)
}
