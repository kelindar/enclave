package munito

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

// FileEntry is provider-native directory metadata; Path may be omitted.
type FileEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`
	Type       string `json:"type,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Mode       int64  `json:"mode,omitempty"`
	ModifiedAt int64  `json:"modified_at,omitempty"`
}

// ListFiles lists provider-native entries; relative paths are relative to /workspace.
func (c *Client) ListFiles(ctx context.Context, ref sandbox.SandboxRef, path string) ([]FileEntry, error) {
	return list[FileEntry](ctx, c, fileListRoute(ref, path, false), "decode Munito file list", "data", "files", "entries", "items")
}

// DeleteFile removes a file or recursively a directory; missing paths remain provider errors.
func (c *Client) DeleteFile(ctx context.Context, ref sandbox.SandboxRef, path string, recursive bool) error {
	return c.doJSON(ctx, http.MethodDelete, fileListRoute(ref, path, recursive), nil)
}

func fileListRoute(ref sandbox.SandboxRef, path string, recursive bool) route {
	query := url.Values{"path": {path}}
	httpwire.SetQueryFlag(query, "recursive", recursive)
	return sandboxRoute(ref).RejectIf(path == "" || strings.ContainsRune(path, 0) || utf8.RuneCountInString(path) > 4096,
		"access Munito file list", "path must contain 1 to 4096 characters").Append("/files").WithQuery(query)
}
