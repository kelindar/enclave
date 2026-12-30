package sprites_test

import (
	"github.com/kelindar/enclave/internal/conformance"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/driver/sprites"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestInvalidName(t *testing.T) {
	_, err := driver.Create(t.Context(), sprites.New("fixture"), "invalid/name")
	require.Equal(t, "invalid", err.(*driver.Error).Category())
}

func TestEndpoint(t *testing.T) {
	client := &http.Client{Transport: conformance.HTTP(t, nil, conformance.Exchange{
		Request: "POST /v1/sprites", Response: `{"id":"sprite1","name":"fixture"}`,
		Check: func(r *http.Request) { require.Equal(t, "fixture.example", r.URL.Host) },
	})}
	provider := sprites.New("token", sprites.WithHTTPClient(client), sprites.WithEndpoint("https://fixture.example"))
	ref, err := driver.Create(t.Context(), provider, "fixture")
	require.NoError(t, err)
	require.Equal(t, "sprite1", ref.ID)
}
