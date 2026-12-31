package main

import (
	"io"
	"net/http"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kelindar/bench"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBench(t *testing.T) {
	t.Chdir(t.TempDir())
	run(bench.WithDryRun(), bench.WithDuration(time.Microsecond), bench.WithSamples(3))
	assert.NoFileExists(t, "bench.gob")
	assert.PanicsWithValue(t, io.ErrClosedPipe, func() { check(io.ErrClosedPipe) })
}
func TestBridgeErrors(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), "PATCH", "https://bridge.invalid/other", nil)
	require.NoError(t, err)
	_, err = bridge(nil).RoundTrip(req)
	assert.ErrorContains(t, err, "unexpected request")
	req.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))
	_, err = bridge(nil).RoundTrip(req)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
}
