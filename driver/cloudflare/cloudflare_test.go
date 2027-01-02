package cloudflare_test

import (
	"net/http"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreate(t *testing.T) {
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer fixture", r.Header.Get("Authorization"))
		if r.URL.Path == "/v1/capabilities" {
			_, _ = w.Write([]byte(`{"version":1}`))
			return
		}
		assert.Equal(t, "PUT", r.Method)
		assert.Regexp(t, "^/v1/sandboxes/enclave-[a-f0-9]+$", r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	})
	ref, err := driver.Create(t.Context(), cloudflare.New("https://fixture.example", "fixture", cloudflare.WithHTTPClient(&http.Client{})), "")
	require.NoError(t, err)
	require.NotEmpty(t, ref.ID)
}

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(cloudflare.New("https://fixture.example", "fixture", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}

func TestUnsupportedTemplate(t *testing.T) {
	p := cloudflare.New("https://fixture.example", "fixture", cloudflare.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil)}))
	_, err := enclave.Create(t.Context(), p, enclave.WithTemplate(driver.NewTemplate("other", "", "fixture")))
	require.ErrorIs(t, err, driver.ErrUnsupported)
}
