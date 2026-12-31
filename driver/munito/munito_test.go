package munito_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOffline(t *testing.T) {
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "go", body["template"])
		assert.Equal(t, false, body["internet"])
		assert.Equal(t, true, body["persistent"])
		assert.Equal(t, "fixture.example", r.URL.Host)
		assert.Equal(t, "build", r.Header.Get("Idempotency-Key"))
		_, _ = w.Write([]byte(`{"id":"sbx_1","status":"running"}`))
	})
	p := munito.New("key", munito.WithHTTPClient(&http.Client{}), munito.WithEndpoint("https://fixture.example"), munito.WithTemplate("go"), munito.WithOffline(), munito.WithPersistent())
	ref, err := driver.Create(t.Context(), p, "build")
	require.NoError(t, err)
	require.Equal(t, "sbx_1", ref.ID)
}

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(munito.New("key", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}
