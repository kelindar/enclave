package main

import (
	"io"
	"net/http"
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
	transport := conformance.HTTP(t, nil,
		caps,
		conformance.Exchange{Request: "PUT " + path, JSON: "{}", Status: http.StatusNoContent},
		conformance.Exchange{Request: "GET " + path, Response: `{"state":"running"}`},
		caps,
		conformance.Exchange{Request: "POST " + path + "/exec", JSON: `{"argv":["sh","-c","uname -a"]}`, Response: `{"type":"stdout","data":"TGludXgK"}
{"type":"exit","result":{"exit_code":0}}
`},
		caps,
		conformance.Exchange{Request: "PUT " + file, Status: http.StatusNoContent, Check: func(r *http.Request) {
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Equal(t, data, string(body))
		}},
		conformance.Exchange{Request: "GET " + file, Response: data},
		caps,
		conformance.Exchange{Request: "DELETE " + path, Status: http.StatusNoContent},
	)
	p := cloudflare.New("https://bridge.example", "fixture", cloudflare.WithHTTPClient(&http.Client{Transport: transport}))
	require.NoError(t, run(p, "example"))
}
