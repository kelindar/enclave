package sprites

import (
	"context"
	"io"
	"net/http"
	"net/url"
	pathpkg "path"
	"slices"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
	fly "github.com/superfly/sprites-go"
)

// FileEntry includes the provider's octal mode string without conversion.
type FileEntry fly.FsEntry

// FileList is the response from the native fs/list endpoint.
type FileList struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
	Count   int         `json:"count"`
}

// FileListOptions configures listing. An empty WorkingDir defaults to /home/sprite.
type FileListOptions struct {
	WorkingDir string
	Pattern    string
	Recursive  bool
}

// FileMutationOptions controls native filesystem operations. The provider
// defaults apply when WorkingDir is empty. AsRoot and PreserveAttrs are sent
// only when enabled. Recursive is explicit for ownership changes.
type FileMutationOptions struct {
	WorkingDir    string
	AsRoot        bool
	Recursive     bool
	PreserveAttrs bool
}

type fileChange struct {
	Path          string `json:"path,omitempty"`
	Source        string `json:"source,omitempty"`
	Dest          string `json:"dest,omitempty"`
	Mode          string `json:"mode,omitempty"`
	UID           *int   `json:"uid,omitempty"`
	GID           *int   `json:"gid,omitempty"`
	WorkingDir    string `json:"workingDir,omitempty"`
	AsRoot        bool   `json:"asRoot,omitempty"`
	Recursive     *bool  `json:"recursive,omitempty"`
	PreserveAttrs bool   `json:"preserveAttrs,omitempty"`
}

// ListFiles returns a directory's native file metadata.
func (c *Client) ListFiles(ctx context.Context, ref sandbox.SandboxRef, filePath string) ([]FileEntry, error) {
	result, err := c.ListFilesWithOptions(ctx, ref, filePath, FileListOptions{})
	return result.Entries, err
}

// ListFilesWithOptions exposes Sprites' pattern and recursive listing modes.
func (c *Client) ListFilesWithOptions(ctx context.Context, ref sandbox.SandboxRef, filePath string, opts FileListOptions) (FileList, error) {
	target := (route{Path: "/fs/list", Err: validateRef(ref)}).
		RejectIf((filePath != "" && !validPath(filePath)) || strings.ContainsRune(opts.WorkingDir, 0) || strings.ContainsRune(opts.Pattern, 0), "list Sprite files", "")
	query := url.Values{}
	httpwire.SetQueryValue(query, "path", filePath)
	httpwire.SetQueryValue(query, "workingDir", opts.WorkingDir)
	httpwire.SetQueryValue(query, "pattern", opts.Pattern)
	httpwire.SetQueryFlag(query, "recursive", opts.Recursive)
	var result FileList
	target = c.verifyRoute(ctx, ref, target.WithQuery(query), "list Sprite files")
	err := c.jsonCallVerified(ctx, http.MethodGet, target, nil, "Sprite file list", &result)
	return result, err
}

// StatFile uses the provider's list endpoint. It finds a directory's metadata
// in the parent listing, as the official SDK does.
func (c *Client) StatFile(ctx context.Context, ref sandbox.SandboxRef, filePath string) (FileEntry, error) {
	var entry FileEntry
	if !validPath(filePath) {
		return entry, httpwire.Invalid("stat Sprite file")
	}
	listing, err := c.ListFilesWithOptions(ctx, ref, filePath, FileListOptions{})
	if err != nil {
		return entry, err
	}
	clean := pathpkg.Clean(filePath)
	matches := func(candidate FileEntry) bool {
		return pathpkg.Clean(candidate.Path) == clean || candidate.Name == pathpkg.Base(clean)
	}
	if len(listing.Entries) == 1 {
		candidate := listing.Entries[0]
		if (!candidate.IsDir && pathpkg.Clean(candidate.Path) == pathpkg.Clean(listing.Path)) || matches(candidate) {
			return candidate, nil
		}
	}
	if clean == "/" {
		return FileEntry{Name: "/", Path: "/", Type: "directory", Mode: "0755", IsDir: true}, nil
	}
	parent := pathpkg.Dir(clean)
	parentListing, err := c.ListFilesWithOptions(ctx, ref, parent, FileListOptions{})
	if err != nil {
		return entry, err
	}
	if i := slices.IndexFunc(parentListing.Entries, matches); i >= 0 {
		return parentListing.Entries[i], nil
	}
	return entry, &sandbox.Error{Op: "stat Sprite file", Kind: sandbox.ErrNotFound, Outcome: sandbox.Rejected}
}

// DeleteFile removes a file or directory and returns ErrNotFound for missing paths.
func (c *Client) DeleteFile(ctx context.Context, ref sandbox.SandboxRef, filePath string, recursive bool) error {
	return c.DeleteFileWithOptions(ctx, ref, filePath, FileMutationOptions{Recursive: recursive})
}

func (c *Client) DeleteFileWithOptions(ctx context.Context, ref sandbox.SandboxRef, filePath string, opts FileMutationOptions) error {
	const op = "delete Sprite file"
	target := (route{Path: "/fs/delete"}).RejectIf(!validPath(filePath), op, "")
	return c.changeFile(ctx, ref, http.MethodDelete, target, fileChange{Path: filePath}, opts, op)
}

// RenameFile moves a file or directory within the Sprite filesystem.
func (c *Client) RenameFile(ctx context.Context, ref sandbox.SandboxRef, source, dest string) error {
	return c.RenameFileWithOptions(ctx, ref, source, dest, FileMutationOptions{})
}

func (c *Client) RenameFileWithOptions(ctx context.Context, ref sandbox.SandboxRef, source, dest string, opts FileMutationOptions) error {
	const op = "rename Sprite file"
	target := (route{Path: "/fs/rename"}).RejectIf(!validPath(source) || !validPath(dest), op, "")
	opts.Recursive = false
	return c.changeFile(ctx, ref, http.MethodPost, target, fileChange{Source: source, Dest: dest}, opts, op)
}

// CopyFile copies a file or directory. recursive controls directory copies.
func (c *Client) CopyFile(ctx context.Context, ref sandbox.SandboxRef, source, dest string, recursive bool) error {
	return c.CopyFileWithOptions(ctx, ref, source, dest, FileMutationOptions{Recursive: recursive})
}

func (c *Client) CopyFileWithOptions(ctx context.Context, ref sandbox.SandboxRef, source, dest string, opts FileMutationOptions) error {
	const op = "copy Sprite file"
	target := (route{Path: "/fs/copy"}).RejectIf(!validPath(source) || !validPath(dest), op, "")
	return c.changeFile(ctx, ref, http.MethodPost, target, fileChange{Source: source, Dest: dest, PreserveAttrs: opts.PreserveAttrs}, opts, op)
}

// ChmodFile sets octal permissions such as "0755".
func (c *Client) ChmodFile(ctx context.Context, ref sandbox.SandboxRef, filePath, mode string, recursive bool) error {
	return c.ChmodFileWithOptions(ctx, ref, filePath, mode, FileMutationOptions{Recursive: recursive})
}

func (c *Client) ChmodFileWithOptions(ctx context.Context, ref sandbox.SandboxRef, filePath, mode string, opts FileMutationOptions) error {
	const op = "chmod Sprite file"
	target := (route{Path: "/fs/chmod"}).RejectIf(!validPath(filePath) || strings.TrimSpace(mode) == "" || strings.ContainsRune(mode, 0), op, "")
	return c.changeFile(ctx, ref, http.MethodPost, target, fileChange{Path: filePath, Mode: mode}, opts, op)
}

// ChownFile changes file or directory ownership. Pass -1 for uid or gid to
// leave that component unchanged; at least one component must be supplied.
func (c *Client) ChownFile(ctx context.Context, ref sandbox.SandboxRef, filePath string, uid, gid int, recursive bool) error {
	return c.ChownFileWithOptions(ctx, ref, filePath, uid, gid, FileMutationOptions{Recursive: recursive})
}

func (c *Client) ChownFileWithOptions(ctx context.Context, ref sandbox.SandboxRef, filePath string, uid, gid int, opts FileMutationOptions) error {
	const op = "chown Sprite file"
	target := (route{Path: "/fs/chown"}).RejectIf(!validPath(filePath) || (uid < -1 || gid < -1) || (uid == -1 && gid == -1), op, "")
	request := fileChange{Path: filePath, Recursive: &opts.Recursive}
	if uid >= 0 {
		request.UID = &uid
	}
	if gid >= 0 {
		request.GID = &gid
	}
	return c.changeFile(ctx, ref, http.MethodPost, target, request, opts, op)
}

type route = httpwire.Route

func (c *Client) changeFile(ctx context.Context, ref sandbox.SandboxRef, method string, target route, body fileChange, opts FileMutationOptions, op string) error {
	target = target.RejectIf(strings.ContainsRune(opts.WorkingDir, 0), op, "")
	body.WorkingDir, body.AsRoot = opts.WorkingDir, opts.AsRoot
	if body.Recursive == nil && opts.Recursive {
		body.Recursive = &opts.Recursive
	}
	return c.jsonCall(ctx, ref, method, target, body, op, nil)
}

func jsonValue[T any](ctx context.Context, c *Client, ref sandbox.SandboxRef, method string, target route, op string, body any) (T, error) {
	var result T
	err := c.jsonCall(ctx, ref, method, target, body, op, &result)
	return result, err
}

func (c *Client) jsonCall(ctx context.Context, ref sandbox.SandboxRef, method string, target route, body any, op string, dst any) error {
	return c.jsonCallVerified(ctx, method, c.verifyRoute(ctx, ref, target, op), body, op, dst)
}

func (c *Client) verifyRoute(ctx context.Context, ref sandbox.SandboxRef, target route, op string) route {
	if target.Err == nil {
		_, target.Err = c.lookupRef(ctx, ref, op)
		target.Path = spritePath(ref.Name) + target.Path
	}
	return target
}

func (c *Client) jsonCallVerified(ctx context.Context, method string, target route, body any, op string, dst any) error {
	resp, err := c.requestJSON(ctx, method, target, body, "encode "+op)
	if err != nil {
		return err
	}
	if dst != nil {
		return decodeResponse(resp, nil, dst, "decode "+op)
	}
	return drainSpritesResponse(resp, op)
}

func drainSpritesResponse(resp *http.Response, op string) error {
	if resp == nil || resp.Body == nil {
		return nil
	}
	_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	closeErr := resp.Body.Close()
	if drainErr == nil {
		drainErr = closeErr
	}
	if drainErr != nil {
		return &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: responseRequestID(resp), Cause: drainErr}
	}
	return nil
}
