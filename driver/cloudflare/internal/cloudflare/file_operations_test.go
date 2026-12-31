package cloudflare

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func controlFixture(t *testing.T, operation, body, response string) *Client {
	t.Helper()
	return bridgeFixture(t, conformance.Exchange{
		Request: capabilitiesReply.Request, Response: `{"version":1,"operations":["` + operation + `"]}`,
	}, conformance.Exchange{
		Request: "POST /v1/sandboxes/demo/" + operation, JSON: body, Response: response,
	})
}

func TestFileOperations(t *testing.T) {
	const file = "file"
	const relative = `{"path":"file","cwd":"/work","user":"alice"}`
	opts := FileOptions{CWD: "/work", User: "alice"}
	for name, read := range map[string]func(*Client, context.Context, sandbox.SandboxRef, string, FileOptions) (FileStat, error){
		"stat":  (*Client).Stat,
		"lstat": (*Client).Lstat,
	} {
		t.Run(name, func(t *testing.T) {
			c := controlFixture(t, "files/"+name, relative, `{"type":"file","size":"42","mode":420}`)
			info, err := read(c, t.Context(), demoRef, file, opts)
			require.NoError(t, err)
			assert.Equal(t, FileStat{Type: file, Size: 42, Mode: 0644}, info)
		})
	}
	t.Run("directory", func(t *testing.T) {
		c := controlFixture(t, "files/read-directory", `{"path":"/work"}`, `[{"name":"file","type":"file"}]`)
		entries, err := c.ReadDirectory(t.Context(), demoRef, "/work", FileOptions{})
		require.NoError(t, err)
		assert.Equal(t, []DirectoryEntry{{Name: file, Type: file}}, entries)
	})
}

func TestStorage(t *testing.T) {
	ctx := t.Context()
	for name, tc := range map[string]struct {
		body string
		call func(*Client) error
	}{
		"files/mkdir":  {`{"path":"dir","recursive":true}`, func(c *Client) error { return c.Mkdir(ctx, demoRef, "dir", true, FileOptions{}) }},
		"files/rename": {`{"path":"old","destination":"new"}`, func(c *Client) error { return c.Rename(ctx, demoRef, "old", "new", FileOptions{}) }},
		"files/remove": {`{"path":"dir","force":true}`, func(c *Client) error { return c.Remove(ctx, demoRef, "dir", false, true, FileOptions{}) }},
		"mount": {`{"path":"/mnt","source":"bucket","read_only":true}`, func(c *Client) error {
			return c.Mount(ctx, demoRef, MountOptions{Path: "/mnt", Source: "bucket", ReadOnly: true})
		}},
		"unmount":           {`{"path":"/mnt"}`, func(c *Client) error { return c.Unmount(ctx, demoRef, "/mnt") }},
		"restore-directory": {`{"id":"backup","directory":"/new"}`, func(c *Client) error { return c.RestoreDirectory(ctx, demoRef, "backup", "/new") }},
		"delete-backup":     {`{"id":"backup"}`, func(c *Client) error { return c.DeleteBackup(ctx, demoRef, "backup") }},
	} {
		t.Run(name, func(t *testing.T) { assert.NoError(t, tc.call(controlFixture(t, name, tc.body, ""))) })
	}

	c := controlFixture(t, "inspect-mount", `{"path":"/mnt"}`, `{"attachment":"ready","fuse":"ok"}`)
	state, err := c.InspectMount(ctx, demoRef, "/mnt")
	require.NoError(t, err)
	assert.Equal(t, MountState{Attachment: "ready", Fuse: "ok"}, state)
	c = controlFixture(t, "backup-directory", `{"directory":"/data","storage":"bucket"}`, `{"id":"backup","directory":"/data"}`)
	backup, err := c.BackupDirectory(ctx, demoRef, BackupOptions{Directory: "/data", Storage: "bucket"})
	require.NoError(t, err)
	assert.Equal(t, Backup{ID: "backup", Directory: "/data"}, backup)
}

func TestPathGuards(t *testing.T) {
	ctx, c := t.Context(), bridgeFixture(t)
	for name, path := range map[string]string{
		"root": "/", "relative": "tmp", "unclean": "/tmp/../file", "nul": "/tmp/\x00",
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, c.Mount(ctx, demoRef, MountOptions{Path: path, Source: "store"}), sandbox.ErrInvalid)
			assert.ErrorIs(t, c.RestoreDirectory(ctx, demoRef, "id", path), sandbox.ErrInvalid)
			_, err := c.BackupDirectory(ctx, demoRef, BackupOptions{Directory: path, Storage: "store"})
			assert.ErrorIs(t, err, sandbox.ErrInvalid)
		})
	}
	for _, path := range []string{"", "bad\x00"} {
		assert.ErrorIs(t, c.ReadFile(ctx, demoRef, path, io.Discard), sandbox.ErrInvalid)
		assert.ErrorIs(t, c.Rename(ctx, demoRef, path, "ok", FileOptions{}), sandbox.ErrInvalid)
		assert.ErrorIs(t, c.Rename(ctx, demoRef, "ok", path, FileOptions{}), sandbox.ErrInvalid)
	}
	assert.ErrorIs(t, c.ReadFile(ctx, demoRef, "ok", nil), sandbox.ErrInvalid)
	assert.ErrorIs(t, c.Mount(ctx, demoRef, MountOptions{Path: "/ok"}), sandbox.ErrInvalid)
	_, err := c.BackupDirectory(ctx, demoRef, BackupOptions{Directory: "/ok"})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.ErrorIs(t, c.RestoreDirectory(ctx, demoRef, "", "/ok"), sandbox.ErrInvalid)
	c = controlFixture(t, "restore-directory", `{"id":"id"}`, "")
	assert.NoError(t, c.RestoreDirectory(ctx, demoRef, "id", ""))
}
