package sprites

import (
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileNative(t *testing.T) {
	client := spriteRoutes(t,
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/fs/list?path=%2Fwork&pattern=%2A.txt&recursive=true&workingDir=%2Fhome%2Fsprite",
			Response: `{"path":"/work","count":1,"entries":[{"name":"a.txt","path":"/work/a.txt","type":"file","size":3,"mode":"0644","isDir":false}]}`},
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "DELETE /v1/sprites/sprite-1/fs/delete", JSON: `{"path":"/work/a.txt"}`, Status: http.StatusNoContent},
	)
	entries, err := client.ListFilesWithOptions(t.Context(), testRef(), "/work", FileListOptions{WorkingDir: "/home/sprite", Pattern: "*.txt", Recursive: true})
	require.NoError(t, err)
	require.Len(t, entries.Entries, 1)
	assert.Equal(t, "a.txt", entries.Entries[0].Name)
	require.NoError(t, client.DeleteFile(t.Context(), testRef(), "/work/a.txt", false))
}
