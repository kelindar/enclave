package cloudflare

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
)

func TestBridgeGuards(t *testing.T) {
	client := bridgeFixture(t,
		conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":2}`},
		conformance.Exchange{Request: "GET /v1/sandboxes/demo/files?path=%2Ftmp%2Ffile", Response: `{"code":"state"}`, Status: http.StatusConflict},
		capabilitiesReply,
		conformance.Exchange{Request: "PUT /v1/sandboxes/demo/files?path=%2Ftmp%2Ffile", Response: `{"code":"state"}`, Status: http.StatusConflict},
	)
	_, err := client.Create(t.Context(), sandbox.CreateOptions{RequestID: " "})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = client.Create(t.Context(), sandbox.CreateOptions{RequestID: "demo"})
	assert.ErrorIs(t, err, sandbox.ErrUnsupported)
	assert.ErrorIs(t, client.ReadFile(t.Context(), demoRef, "/tmp/file", io.Discard), sandbox.ErrState)
	assert.ErrorIs(t, client.WriteFile(t.Context(), demoRef, "/tmp/file", strings.NewReader("test")), sandbox.ErrState)
}
