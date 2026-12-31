package upstash

import (
	"bytes"
	"io"
	"net/http"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRawFileTransfer(t *testing.T) {
	payload := []byte{0, 255, 254, '\n'}
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/files/upload", Status: http.StatusNoContent, Check: func(req *http.Request) {
			assert.Nil(t, req.GetBody)
			form, err := req.MultipartReader()
			require.NoError(t, err)
			for _, field := range []struct {
				name string
				data []byte
			}{{"paths", []byte("/tmp/probe.bin")}, {"files", payload}} {
				part, err := form.NextPart()
				require.NoError(t, err)
				assert.Equal(t, field.name, part.FormName())
				got, err := io.ReadAll(part)
				require.NoError(t, err)
				assert.Equal(t, field.data, got)
			}
			_, err = form.NextPart()
			assert.ErrorIs(t, err, io.EOF)
		}},
		conformance.Exchange{Request: "GET /v2/box/box_1/files/download?folder=%2Ftmp%2Fprobe.bin", Response: string(payload)},
	)

	type nonSeekable struct{ io.Reader }
	require.NoError(t, client.WriteFile(t.Context(), ref(), "/tmp/probe.bin", nonSeekable{bytes.NewReader(payload)}))
	assert.Equal(t, payload, conformance.ReadContents(t, t.Context(), client.ReadFile, ref(), "/tmp/probe.bin"))
}

func TestTransferGuards(t *testing.T) {
	c := boxRoutes(t)
	ctx := t.Context()
	for _, path := range []string{"", "/", "x\n", "x\x00"} {
		assert.ErrorIs(t, c.WriteFile(ctx, ref(), path, bytes.NewReader(nil)), sandbox.ErrInvalid)
	}
	assert.ErrorIs(t, c.WriteFile(ctx, ref(), "a", nil), sandbox.ErrInvalid)
	assert.ErrorIs(t, c.WriteBase64File(ctx, ref(), "a", nil), sandbox.ErrInvalid)
	assert.ErrorIs(t, c.WriteBase64File(ctx, ref(), "a", iotest.ErrReader(io.ErrClosedPipe)), io.ErrClosedPipe)
	assert.ErrorIs(t, c.WriteBase64File(ctx, ref(), "a", bytes.NewReader(make([]byte, 1025))), sandbox.ErrInvalid)

	for name, tc := range map[string]struct {
		body string
		want error
	}{
		"malformed":      {"{", sandbox.ErrUnknown},
		"invalid base64": {`{"content":"!!!"}`, sandbox.ErrUnknown},
		"too large":      {`{"content":"YWI="}`, sandbox.ErrInvalid},
		"sink failed":    {`{"content":"YQ=="}`, io.ErrClosedPipe},
	} {
		t.Run(name, func(t *testing.T) {
			client := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box/box_1/files/read?encoding=base64&path=%2Fa", Response: tc.body})
			client.maxFileBytes = 1
			reader, writer := io.Pipe()
			require.NoError(t, reader.Close())
			assert.ErrorIs(t, client.ReadBase64File(t.Context(), ref(), "/a", writer), tc.want)
			assert.NoError(t, writer.Close())
		})
	}
}
