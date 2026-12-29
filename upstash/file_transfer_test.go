package upstash

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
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
