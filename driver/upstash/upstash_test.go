package upstash_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshot(t *testing.T) {
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/box/from-snapshot", r.URL.Path)
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "seed", body["snapshot_id"])
		assert.Equal(t, "chat", body["name"])
		assert.Contains(t, body, "attach_headers")
		_, _ = w.Write([]byte(`{"id":"box_1","name":"chat","status":"running"}`))
	})
	p := upstash.Config{BaseURL: "https://fixture.example", APIKey: "key", Snapshot: "seed", Headers: map[string]map[string]string{"gateway.example": {"Authorization": "fixture"}}}
	ref, err := driver.Create(t.Context(), p.Provider(), "chat")
	require.NoError(t, err)
	require.Equal(t, "box_1", ref.ID)
}
