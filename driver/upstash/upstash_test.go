package upstash_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshot(t *testing.T) {
	snapshots := map[string]string{"override": "other", "chat": "seed"}
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v2/box/from-snapshot", r.URL.Path)
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		name, ok := body["name"].(string)
		assert.True(t, ok)
		assert.Contains(t, snapshots, name)
		assert.Equal(t, snapshots[name], body["snapshot_id"])
		assert.Contains(t, body, "attach_headers")
		assert.Equal(t, "fixture.example", r.URL.Host)
		assert.Equal(t, map[string]any{"mode": "custom", "denied_cidrs": nil, "allowed_cidrs": nil, "allowed_domains": []any{"example.org"}}, body["network_policy"])
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"id": "box_1", "name": name, "status": "running"}))
	})
	p := upstash.New("key", upstash.WithHTTPClient(&http.Client{}), upstash.WithEndpoint("https://fixture.example"), upstash.WithSnapshot("seed"), upstash.WithAllowedDomains("example.org"),
		upstash.WithHeaders(map[string]map[string]string{"gateway.example": {"Authorization": "fixture"}}))
	for name, snapshot := range snapshots {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := []enclave.Option{enclave.WithName(name)}
			if name == "override" {
				opts = append(opts, enclave.WithTemplate(upstash.Snapshot(snapshot)))
			}
			box, err := enclave.Create(t.Context(), p, opts...)
			require.NoError(t, err)
			assert.Equal(t, "box_1", box.Ref().ID)
			assert.Equal(t, name, box.Ref().Name)
			assert.NoError(t, box.Close())
		})
	}
}

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(upstash.New("key", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}

func TestRuntime(t *testing.T) {
	client := &http.Client{Transport: conformance.HTTP(t, nil, conformance.Exchange{Request: "POST /v2/box", JSON: `{"name":"task","runtime":"node"}`, Response: `{"id":"fresh"}`})}
	source := upstash.New("key", upstash.WithHTTPClient(client), upstash.WithRuntime("node"), upstash.WithSnapshot("seed"), upstash.WithSnapshot(""))
	got, err := driver.Create(t.Context(), source, "task")
	require.NoError(t, err)
	assert.Equal(t, "fresh", got.ID)
}

func TestInvalidSnapshot(t *testing.T) {
	p := upstash.New("key", upstash.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil)}))
	for _, value := range []string{"", " ", "bad\x00name", "\xff"} {
		box, err := enclave.Create(t.Context(), p, enclave.WithTemplate(upstash.Snapshot(value)))
		assert.Nil(t, box)
		assert.ErrorIs(t, err, driver.ErrInvalid)
	}
}
