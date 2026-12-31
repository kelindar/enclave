package execwire

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type shortSink struct{}

func (shortSink) Write([]byte) (int, error) { return 0, nil }

func TestFrameErrors(t *testing.T) {
	assert.NoError(t, Write(nil, []byte("x")))
	assert.ErrorIs(t, Write(shortSink{}, []byte("x")), io.ErrShortWrite)
	assert.ErrorIs(t, NDJSON(iotest.ErrReader(io.ErrUnexpectedEOF), 4096)(new(Frame)), io.ErrUnexpectedEOF)
	decode := func(f Frame) (Frame, error) {
		if f.Type == "bad" {
			return Frame{}, io.ErrUnexpectedEOF
		}
		return f, nil
	}
	classify := func(write bool, cause error) error {
		if write || cause != nil {
			return cause
		}
		return io.ErrNoProgress
	}
	for name, tc := range map[string]struct {
		raw       string
		err, want error
	}{
		"dispatch":       {"", io.ErrClosedPipe, io.ErrClosedPipe},
		"no data":        {"", nil, io.EOF},
		"bad frame":      {`{"type":"bad"}`, nil, io.ErrUnexpectedEOF},
		"unknown":        {`{"type":"unknown"}`, nil, io.ErrNoProgress},
		"missing status": {`{"type":"exit"}`, nil, io.ErrNoProgress},
		"write":          {`{"type":"stdout","data":"YQ=="}`, nil, io.ErrShortWrite},
	} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{Body: io.NopCloser(strings.NewReader(tc.raw))}
			_, err := ReadResponse(resp, tc.err, 4096, decode, shortSink{}, nil, classify)
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

func TestStreamTruncation(t *testing.T) {
	for _, out := range []bool{true, false} {
		events := []Frame{{Ignore: true}, {Type: "exit"}}
		events[0].Result.StdoutTruncated = out
		events[0].Result.StderrTruncated = !out
		events[1].Result.ExitCode = new(0)
		next := func(any) error { return nil }
		decode := func(Frame) (Frame, error) { f := events[0]; events = events[1:]; return f, nil }
		result, err := Read(next, decode, nil, nil, func(bool, error) error { return errors.New("bad frame") })
		require.NoError(t, err)
		assert.Equal(t, out, result.StdoutTruncated)
		assert.Equal(t, !out, result.StderrTruncated)
	}
}
