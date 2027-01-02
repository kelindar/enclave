package sprites

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const childName = "child"

func TestForkStream(t *testing.T) {
	client := spriteRoutes(t, conformance.Exchange{
		Request: "POST /v1/sprites/template/fork",
		JSON:    `{"id":"v1","new_sprite_name":"child"}`,
		ResponseBody: iotest.OneByteReader(strings.NewReader(
			`{"type":"info"}` + "\n" + `{"type":"fork","sprite":{"id":"child-id","name":"child"}}`)),
	})
	ref, err := client.Fork(t.Context(), "template", "v1", childName)
	require.NoError(t, err)
	assert.Equal(t, sandbox.SandboxRef{Provider: provider, ID: "child-id", Name: childName}, ref)
}

func TestForkFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		response string
		kind     error
		outcome  sandbox.Outcome
	}{
		{"empty", 200, "", sandbox.ErrUnknown, sandbox.Unknown},
		{"progress", 200, `{"type":"complete","data":"v1"}`, sandbox.ErrUnknown, sandbox.Unknown},
		{"truncated", 200, `{"type":"fork","sprite":`, sandbox.ErrUnknown, sandbox.Unknown},
		{"source", 200, `{"type":"fork","sprite":{"name":"base","id":"s1"}}`, sandbox.ErrUnknown, sandbox.Unknown},
		{"missing child name", 200, `{"type":"fork","sprite":{"id":"s1"}}`, sandbox.ErrUnknown, sandbox.Unknown},
		{"missing child id", 200, `{"type":"fork","sprite":{"name":"child"}}`, sandbox.ErrUnknown, sandbox.Unknown},
		{"busy", 200, `{"type":"error","error":{"code":"source_busy","message":"busy"}}`, sandbox.ErrConflict, sandbox.Rejected},
		{"missing", 200, `{"type":"error","error":{"code":"not_found"}}`, sandbox.ErrNotFound, sandbox.Rejected},
		{"capacity", 200, `{"type":"error","error":{"code":"fork_limit_reached"}}`, sandbox.ErrRateLimit, sandbox.Rejected},
		{"unknown", 200, `{"type":"error","error":{"code":"internal"}}`, sandbox.ErrUnknown, sandbox.Unknown},
		{"checkpoint", 404, "", sandbox.ErrNotFound, sandbox.Rejected},
		{"conflict", 409, "", sandbox.ErrConflict, sandbox.Rejected},
		{"throttled", 429, "", sandbox.ErrRateLimit, sandbox.Rejected},
		{"server", 503, "", sandbox.ErrTemporary, sandbox.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exchange := conformance.Exchange{
				Request: "POST /v1/sprites/base/fork", Status: tc.status, Response: tc.response,
				ResponseHeaders: http.Header{"X-Request-Id": {"req"}},
			}
			if tc.status == 429 {
				exchange.ResponseHeaders.Set("Retry-After", "12")
			}
			client := spriteRoutes(t, exchange)
			ref, err := client.Fork(t.Context(), "base", "v1", childName)
			var failure *sandbox.Error
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.kind, failure.Kind)
			assert.Equal(t, tc.outcome, failure.Outcome)
			assert.Equal(t, "req", failure.RequestID)
			if tc.status == 429 {
				require.NotNil(t, failure.RetryAfter)
				assert.WithinDuration(t, time.Now().Add(12*time.Second), *failure.RetryAfter, time.Second)
			}
			assert.Equal(t, sandbox.SandboxRef{Provider: provider, Name: childName}, ref)
		})
	}
}

func TestForkLostResponse(t *testing.T) {
	client := spriteRoutes(t, conformance.Exchange{Request: "POST /v1/sprites/base/fork", Err: io.ErrUnexpectedEOF})
	ref, err := client.Fork(t.Context(), "base", "v1", childName)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, sandbox.SandboxRef{Provider: provider, Name: childName}, ref)
}
