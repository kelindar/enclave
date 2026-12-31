package sprites_test

import (
	"net/http"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInvalidName(t *testing.T) {
	_, err := driver.Create(t.Context(), sprites.New("fixture"), "invalid/name")
	assert.ErrorIs(t, err, driver.ErrInvalid)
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

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(sprites.New("fixture", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}

func TestAllowDomains(t *testing.T) {
	const record = `{"id":"s1","name":"demo"}`
	client := &http.Client{Transport: conformance.HTTP(t, nil,
		conformance.Exchange{Request: "POST /v1/sprites", Response: record},
		conformance.Exchange{Request: "GET /v1/sprites/demo", Response: record},
		conformance.Exchange{Request: "POST /v1/sprites/demo/policy/network", JSON: `{"rules":[{"domain":"a.example","action":"allow"},{"domain":"b.example","action":"allow"}]}`})}
	ctx := t.Context()
	box, err := enclave.Create(ctx, sprites.New("key", sprites.WithHTTPClient(client)), enclave.WithName("demo"))
	require.NoError(t, err)
	hosts := []string{"a.example", "b.example"}
	assert.NoError(t, sprites.AllowDomains(ctx, box, hosts))
	assert.ErrorIs(t, sprites.AllowDomains(ctx, box, nil), driver.ErrInvalid)
	assert.ErrorIs(t, sprites.AllowDomains(ctx, nil, hosts), driver.ErrInvalid)
	assert.ErrorIs(t, sprites.AllowDomains(ctx, &enclave.Sandbox{}, hosts), driver.ErrUnsupported)
	assert.NoError(t, box.Close())
}
