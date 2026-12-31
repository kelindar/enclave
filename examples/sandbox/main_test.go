package main

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/require"
)

func TestSandbox(t *testing.T) {
	const path = "/v1/sandboxes/example"
	const file = path + "/files?path=%2Ftmp%2Fenclave-example.bin"
	const data = "hi\x00\xff"
	caps := conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":1}`}
	steps := []conformance.Exchange{
		caps,
		{Request: "PUT " + path, JSON: "{}", Status: http.StatusNoContent},
		{Request: "GET " + path, Response: `{"state":"running"}`},
		caps,
		{Request: "POST " + path + "/exec", JSON: `{"argv":["sh","-c","uname -a"]}`, Response: `{"type":"stdout","data":"TGludXgK"}
{"type":"exit","result":{"exit_code":0}}
`},
		caps,
		{Request: "PUT " + file, Status: http.StatusNoContent, Check: func(r *http.Request) {
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Equal(t, data, string(body))
		}},
		{Request: "GET " + file, Response: data},
		caps,
		{Request: "DELETE " + path, Status: http.StatusNoContent},
	}
	for _, tc := range []struct {
		name         string
		step, status int
		body         string
	}{
		{"success", 0, 0, ""},
		{"create", 1, 400, ""},
		{"status", 2, 400, ""},
		{"failed", 2, 200, `{"state":"failed"}`},
		{"exec", 4, 400, ""},
		{"write", 6, 400, ""},
		{"read", 7, 400, ""},
		{"corrupt", 7, 200, "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := steps
			if tc.status != 0 {
				script = slices.Clone(steps[:tc.step+1])
				script[tc.step].Status = tc.status
				script[tc.step].Response = tc.body
				if tc.step > 1 {
					script = append(script, steps[8:]...)
				}
			}
			client := &http.Client{Transport: conformance.HTTP(t, nil, script...)}
			p := cloudflare.New("https://bridge.example", "fixture", cloudflare.WithHTTPClient(client))
			err := run(p, "example")
			if tc.status == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestProviders(t *testing.T) {
	for _, key := range []string{"SPRITES_TOKEN", "MUNITO_API_KEY", "UPSTASH_BOX_API_KEY", "ENCLAVE_CLOUDFLARE_TOKEN"} {
		t.Setenv(key, "fixture")
	}
	t.Setenv("ENCLAVE_CLOUDFLARE_URL", "https://bridge.example")
	for _, name := range []string{"sprites", "munito", "upstash", "cloudflare"} {
		p, err := provider(name)
		require.NoError(t, err)
		require.NotZero(t, p)
	}
	_, err := provider("unknown")
	require.ErrorContains(t, err, "unknown provider")
}
