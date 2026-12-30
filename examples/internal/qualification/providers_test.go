package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestMunitoProvision(t *testing.T) {
	t.Setenv("MUNITO_API_KEY", "key")
	t.Setenv("MUNITO_ENDPOINT", "https://fixture.example")
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "agent", body["template"])
		require.Equal(t, true, body["persistent"])
		require.Equal(t, true, body["internet"])
		require.Equal(t, map[string]any{"enclave_request_id": "run"}, body["metadata"])
		_, _ = w.Write([]byte(`{"id":"sbx_1","status":"running"}`))
	})
	p, create, err := providerClient("munito", nil)
	require.NoError(t, err)
	require.Implements(t, (*requestResolver)(nil), p)
	opts := sandbox.CreateOptions{RequestID: "run"}
	_, err = create(t.Context(), opts, map[string]map[string]string{"example.com": {"X-Test": "marker"}})
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
	ref, err := create(t.Context(), opts, nil)
	require.NoError(t, err)
	require.Equal(t, "sbx_1", ref.ID)
}
