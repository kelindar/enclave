package sprites

import (
	"io"
	"net/http"
	"net/url"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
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

func TestStatFile(t *testing.T) {
	const sub = "/sub"
	const list = "GET /v1/sprites/sprite-1/fs/list?path="
	const dir = `{"entries":[{"name":"sub","path":"/sub","isDir":true}]}`
	for name, tc := range map[string]struct {
		path, body, parent, want string
		kind                     error
	}{
		"regular":          {sub, `{"path":"/mapped","entries":[{"name":"mapped","path":"/mapped"}]}`, "", "mapped", nil},
		"by name":          {sub, dir, "", "sub", nil},
		"root":             {"/", `{"entries":[]}`, "", "/", nil},
		"nested directory": {sub, `{"path":"/mapped","entries":[{"name":"mapped","path":"/mapped","isDir":true}]}`, dir, "sub", nil},
		"parent":           {sub, `{"path":"/sub","entries":[{"name":"nested","path":"/sub/nested"}]}`, dir, "sub", nil},
		"missing":          {sub, `{"entries":[]}`, "{}", "", sandbox.ErrNotFound},
		"missing list":     {sub, "{", "", "", sandbox.ErrUnknown},
		"bad parent":       {sub, "{}", "{", "", sandbox.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			requests := []conformance.Exchange{{Request: list + url.QueryEscape(tc.path), Response: tc.body}}
			if tc.parent != "" {
				requests = append(requests, conformance.Exchange{Request: list + "%2F", Response: tc.parent})
			}
			entry, err := verifiedRoutes(t, requests...).StatFile(t.Context(), testRef(), tc.path)
			assert.ErrorIs(t, err, tc.kind)
			assert.Equal(t, tc.want, entry.Name)
		})
	}
	c := spriteRoutes(t)
	_, err := c.StatFile(t.Context(), testRef(), "")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = c.ListFiles(t.Context(), testRef(), "\x00")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.ErrorIs(t, c.WriteFile(t.Context(), testRef(), "bad", nil), sandbox.ErrInvalid)
}

func TestFileChanges(t *testing.T) {
	ref := testRef()
	ctx := t.Context()
	for name, tc := range map[string]struct {
		operation, body string
		call            func(*Client) error
	}{
		"copy":  {"copy", `{"source":"a","dest":"b","recursive":true}`, func(c *Client) error { return c.CopyFile(ctx, ref, "a", "b", true) }},
		"chmod": {"chmod", `{"path":"a","mode":"0700"}`, func(c *Client) error { return c.ChmodFile(ctx, ref, "a", "0700", false) }},
		"uid":   {"chown", `{"path":"a","uid":1,"recursive":false}`, func(c *Client) error { return c.ChownFile(ctx, ref, "a", 1, -1, false) }},
		"gid":   {"chown", `{"path":"a","gid":0,"recursive":true}`, func(c *Client) error { return c.ChownFile(ctx, ref, "a", -1, 0, true) }},
	} {
		t.Run(name, func(t *testing.T) {
			c := verifiedRoutes(t, conformance.Exchange{Request: "POST /v1/sprites/sprite-1/fs/" + tc.operation, JSON: tc.body})
			assert.NoError(t, tc.call(c))
		})
	}
	c := verifiedRoutes(t, conformance.Exchange{Request: "POST /v1/sprites/sprite-1/fs/rename", ResponseBody: iotest.ErrReader(io.ErrClosedPipe)})
	err := c.RenameFile(ctx, ref, "a", "b")
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
}
