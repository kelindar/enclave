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
		assert.Equal(t, "build", r.Header.Get("Idempotency-Key"))
		_, _ = w.Write([]byte(`{"id":"sbx_1","status":"running"}`))
	})
	p := munito.Config{APIKey: "key", Endpoint: "https://fixture.example", Template: "go", Offline: true}
	ref, err := driver.Create(t.Context(), p.Provider(), "build")
	require.NoError(t, err)
	require.Equal(t, "sbx_1", ref.ID)
}
