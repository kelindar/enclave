package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

const bridgeName = "cloudflare"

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

func TestRecoveryCLI(t *testing.T) {
	clearAgentEnv(t)
	t.Setenv("ENCLAVE_CLOUDFLARE_URL", "https://bridge.example")
	t.Setenv("ENCLAVE_CLOUDFLARE_TOKEN", "fixture")
	o := options{providerName: bridgeName, file: filepath.Join(t.TempDir(), "session"), cwd: fixtureDir, remove: true}
	fail := false
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case fail:
			w.WriteHeader(http.StatusBadRequest)
		case strings.HasSuffix(r.URL.Path, "capabilities"):
			require.NoError(t, json.NewEncoder(w).Encode(map[string]int{"version": 1}))
		case r.Method == "DELETE":
			w.WriteHeader(204)
		default:
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{"state": "running"}))
		}
	})
	require.NoError(t, saveState(o.file, savedState{Pending: &pendingCreation{fixtureSprites, "run"}}))
	require.ErrorContains(t, o.run(nil), "check pending")
	require.NoError(t, saveState(o.file, savedState{Pending: &pendingCreation{bridgeName, "run"}}))
	require.ErrorContains(t, o.run(nil), "recovered sandbox")
	t.Setenv("ENCLAVE_AGENT_ARGV", `["worker"]`)
	o.remove = false
	require.ErrorContains(t, o.run(nil), "no agent session")
	o.remove = true
	fail = true
	require.Error(t, o.run(nil))
	require.FileExists(t, o.file)
	fail = false
	require.NoError(t, o.run(nil))
	require.NoFileExists(t, o.file)
}

func TestBatchCLI(t *testing.T) {
	clearAgentEnv(t)
	t.Setenv("ENCLAVE_AGENT_ARGV", `["worker"]`)
	t.Setenv("ENCLAVE_CLOUDFLARE_URL", "https://bridge.example")
	t.Setenv("ENCLAVE_CLOUDFLARE_TOKEN", "fixture")
	conformance.Serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	o := options{providerName: bridgeName, cwd: fixtureDir, prompts: []string{"one", "two", "three"}}
	require.Error(t, o.run(nil))
	t.Setenv("ENCLAVE_AGENT_NEXT_OUTBOUND_TOKEN", "token")
	require.ErrorContains(t, o.run(nil), "mutable")
}

func TestUpstashProvision(t *testing.T) {
	t.Setenv("UPSTASH_BOX_API_KEY", "key")
	t.Setenv("UPSTASH_BOX_BASE_URL", "https://fixture.example")
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		w.WriteHeader(http.StatusBadRequest)
	})
	_, create, err := providerClient("upstash", nil)
	require.NoError(t, err)
	for _, id := range []string{"", "snapshot"} {
		t.Setenv("ENCLAVE_UPSTASH_SNAPSHOT_ID", id)
		_, err = create(t.Context(), sandbox.CreateOptions{RequestID: "example"}, nil)
		require.Error(t, err)
	}
}

func TestTemplateProviders(t *testing.T) {
	client := &http.Client{Transport: conformance.HTTP(t, nil)}
	for name, tc := range map[string]struct {
		provider enclave.Provider
		template enclave.Template
		kind     error
	}{
		"sprites with snapshot":      {sprites.New("key", sprites.WithHTTPClient(client)), upstash.Snapshot("snapshot"), sandbox.ErrInvalid},
		"upstash with template":      {upstash.New("key", upstash.WithHTTPClient(client)), munito.Template("image"), sandbox.ErrInvalid},
		"munito with checkpoint":     {munito.New("key", munito.WithHTTPClient(client)), sprites.Checkpoint("base", "v1"), sandbox.ErrInvalid},
		"cloudflare with checkpoint": {cloudflare.New("https://fixture.example", "key", cloudflare.WithHTTPClient(client)), sprites.Checkpoint("base", "v1"), sandbox.ErrUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			box, err := enclave.Create(t.Context(), tc.provider, enclave.WithTemplate(tc.template))
			require.ErrorIs(t, err, tc.kind)
			require.Nil(t, box)
		})
	}
}
