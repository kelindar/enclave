package munito

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestNativeAccess(t *testing.T) {
	ref := sandbox.SandboxRef{Provider: Provider, ID: "sbx_1"}
	client := testRoutes(t,
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/files?path=%2Fworkspace", Response: `{"object":"list","data":[{"name":"main.go","path":"/workspace/main.go","type":"file","size":12},{"name":"src","type":"directory"}]}`},
		conformance.Exchange{Request: "DELETE /sandboxes/sbx_1/files?path=%2Fworkspace%2Fsrc&recursive=true", Status: http.StatusNoContent},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/ports", Response: `{"ports":[{"port":8080,"url":"https://8080-sbx.munito.run","public":false}]}`},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/ports/8080", Response: `{"port":8080,"url":"https://8080-sbx.munito.run","public":false,"token":"sandbox-token"}`},
		conformance.Exchange{Request: "PUT /sandboxes/sbx_1/ports/8080", Response: `{"port":8080,"url":"https://8080-sbx.munito.run","public":true}`, JSON: `{"public":true}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/ports/8080/url", Response: `{"port":8080,"url":"https://signed.munito.run/abc","expires_at":1700000600}`, JSON: `{"expires_in":600}`},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1/ssh", Response: `{"host":"ssh.munito.run","port":22,"username":"sbx_1","host_key":"ssh-ed25519 AAA","keys":["ssh-ed25519 BBB"]}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/ssh/access", Response: `{"command":"ssh sbh_abc@ssh.munito.run","host_key":"ssh-ed25519 AAA","expires_at":1700000600}`, JSON: `{"expires_in":600}`},
		conformance.Exchange{Request: "PUT /sandboxes/sbx_1/ssh", Response: `{"keys":["ssh-ed25519 CCC"]}`, JSON: `{"keys":["ssh-ed25519 CCC"]}`},
	)
	ctx := context.Background()

	entries := testValue(t, func() ([]FileEntry, error) { return client.ListFiles(ctx, ref, "/workspace") })
	require.Equal(t, []FileEntry{{Name: "main.go", Path: "/workspace/main.go", Type: "file", Size: 12}, {Name: "src", Type: "directory"}}, entries)
	require.NoError(t, client.DeleteFile(ctx, ref, "/workspace/src", true))

	ports := testValue(t, func() ([]Port, error) { return client.ListPorts(ctx, ref) })
	require.Equal(t, []Port{{Port: 8080, URL: "https://8080-sbx.munito.run", Public: false}}, ports)
	port := testValue(t, func() (Port, error) { return client.GetPort(ctx, ref, 8080) })
	require.Equal(t, "sandbox-token", port.Token)
	port = testValue(t, func() (Port, error) { return client.SetPort(ctx, ref, 8080, true) })
	require.True(t, port.Public)
	port = testValue(t, func() (Port, error) { return client.SignPortURL(ctx, ref, 8080, 600) })
	require.Equal(t, "https://signed.munito.run/abc", port.URL)
	require.Equal(t, int64(1700000600), port.ExpiresAt)

	info := testValue(t, func() (SSHInfo, error) { return client.GetSSH(ctx, ref) })
	require.Equal(t, "ssh.munito.run", info.Host)
	require.Equal(t, "ssh-ed25519 AAA", info.HostKey)
	info = testValue(t, func() (SSHInfo, error) { return client.CreateSSHAccess(ctx, ref, 600) })
	require.Equal(t, "ssh sbh_abc@ssh.munito.run", info.Command)
	info = testValue(t, func() (SSHInfo, error) { return client.SetSSHKeys(ctx, ref, []string{"ssh-ed25519 CCC"}) })
	require.Equal(t, []string{"ssh-ed25519 CCC"}, info.Keys)

	t.Run("invalid", func(t *testing.T) {
		_, err := client.GetPort(ctx, ref, 0)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = client.SignPortURL(ctx, ref, 8080, 59)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = client.CreateSSHAccess(ctx, ref, 59)
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		longPath := bytes.Repeat([]byte{'a'}, 4097)
		_, err = client.ListFiles(ctx, ref, string(longPath))
		require.ErrorIs(t, err, sandbox.ErrInvalid)
	})
}
