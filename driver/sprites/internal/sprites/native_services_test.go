package sprites

import (
	"io"
	"testing"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceNative(t *testing.T) {
	client := spriteRoutes(t, lookupReply("sprite-1"), conformance.Exchange{
		Request: "POST /v1/sprites/sprite-1/services/web/start?duration=2s",
		Response: `{"type":"started","timestamp":1}
{"type":"stdout","data":"ready","timestamp":2}
{"type":"complete","timestamp":3}
`,
	})
	stream, err := client.StartService(t.Context(), testRef(), "web", ServiceActionOptions{Duration: 2 * time.Second})
	require.NoError(t, err)
	defer stream.Close()
	for _, want := range []ServiceLogEvent{{Type: "started", Timestamp: 1}, {Type: "stdout", Data: "ready", Timestamp: 2}, {Type: "complete", Timestamp: 3}} {
		event, err := stream.Next()
		require.NoError(t, err)
		assert.Equal(t, &want, event)
	}
	_, err = stream.Next()
	assert.ErrorIs(t, err, io.EOF)
}
