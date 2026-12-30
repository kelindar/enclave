package cloudflare

import (
	"context"
	"path"
	"strings"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

type FileOptions struct {
	CWD  string `json:"cwd,omitempty"`
	User string `json:"user,omitempty"`
}
type FileStat struct {
	Type       string    `json:"type"`
	Size       int64     `json:"size,string"`
	Mode       uint32    `json:"mode"`
	UID        uint32    `json:"uid"`
	GID        uint32    `json:"gid"`
	AccessedAt time.Time `json:"accessed_at"`
	ModifiedAt time.Time `json:"modified_at"`
	ChangedAt  time.Time `json:"changed_at"`
}
type DirectoryEntry struct {
	Name string `json:"name"`
	Type string `json:"type"`
}
type fileRequest struct {
	Path        string `json:"path"`
	Destination string `json:"destination,omitempty"`
	Recursive   bool   `json:"recursive,omitempty"`
	Force       bool   `json:"force,omitempty"`
	FileOptions
}

func (c *Client) Stat(ctx context.Context, ref sandbox.SandboxRef, path string, opts FileOptions) (FileStat, error) {
	req := fileRequest{Path: path, FileOptions: opts}
	return controlValue[FileStat](c, ctx, ref, req.route("stat"), req)
}
func (c *Client) Lstat(ctx context.Context, ref sandbox.SandboxRef, path string, opts FileOptions) (FileStat, error) {
	req := fileRequest{Path: path, FileOptions: opts}
	return controlValue[FileStat](c, ctx, ref, req.route("lstat"), req)
}
func (c *Client) ReadDirectory(ctx context.Context, ref sandbox.SandboxRef, path string, opts FileOptions) ([]DirectoryEntry, error) {
	req := fileRequest{Path: path, FileOptions: opts}
	return controlValue[[]DirectoryEntry](c, ctx, ref, req.route("read-directory"), req)
}
func (c *Client) Mkdir(ctx context.Context, ref sandbox.SandboxRef, path string, recursive bool, opts FileOptions) error {
	req := fileRequest{Path: path, Recursive: recursive, FileOptions: opts}
	return c.control(ctx, ref, req.route("mkdir"), req, nil)
}
func (c *Client) Rename(ctx context.Context, ref sandbox.SandboxRef, source, destination string, opts FileOptions) error {
	req := fileRequest{Path: source, Destination: destination, FileOptions: opts}
	return c.control(ctx, ref, req.route("rename"), req, nil)
}
func (c *Client) Remove(ctx context.Context, ref sandbox.SandboxRef, path string, recursive, force bool, opts FileOptions) error {
	req := fileRequest{Path: path, Recursive: recursive, Force: force, FileOptions: opts}
	return c.control(ctx, ref, req.route("remove"), req, nil)
}
func (req fileRequest) route(operation string) route {
	invalidPath := req.Path == "" || strings.ContainsRune(req.Path, 0) || strings.ContainsRune(req.Destination, 0) ||
		(operation == "rename" && req.Destination == "")
	return (route{Path: "files/" + operation}).RejectIf(invalidPath, "validate Cloudflare file operation", "")
}

type MountOptions struct {
	Path     string `json:"path"`
	Source   string `json:"source"`
	Prefix   string `json:"prefix,omitempty"`
	ReadOnly bool   `json:"read_only"`
}
type MountState struct {
	Attachment string `json:"attachment"`
	Fuse       string `json:"fuse,omitempty"`
	Gateway    string `json:"gateway,omitempty"`
	Upstream   string `json:"upstream,omitempty"`
}
type BackupOptions struct {
	Directory string   `json:"directory"`
	Storage   string   `json:"storage"`
	Exclude   []string `json:"exclude,omitempty"`
}
type Backup struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
}

func (c *Client) Mount(ctx context.Context, ref sandbox.SandboxRef, options MountOptions) error {
	target := (route{Path: "mount"}).RejectIf(!absolutePath(options.Path) || options.Source == "", "mount Cloudflare storage", "")
	return c.control(ctx, ref, target, options, nil)
}
func (c *Client) InspectMount(ctx context.Context, ref sandbox.SandboxRef, mountPath string) (MountState, error) {
	target := mountRoute("inspect-mount", "inspect Cloudflare mount", mountPath)
	return controlValue[MountState](c, ctx, ref, target, map[string]string{"path": mountPath})
}
func (c *Client) Unmount(ctx context.Context, ref sandbox.SandboxRef, mountPath string) error {
	target := mountRoute("unmount", "unmount Cloudflare storage", mountPath)
	return c.control(ctx, ref, target, map[string]string{"path": mountPath}, nil)
}
func mountRoute(operation, action, mountPath string) route {
	return (route{Path: operation}).RejectIf(!absolutePath(mountPath), action, "")
}
func (c *Client) BackupDirectory(ctx context.Context, ref sandbox.SandboxRef, options BackupOptions) (Backup, error) {
	target := (route{Path: "backup-directory"}).RejectIf(!absolutePath(options.Directory) || options.Storage == "", "back up Cloudflare directory", "")
	return controlValue[Backup](c, ctx, ref, target, options)
}
func (c *Client) RestoreDirectory(ctx context.Context, ref sandbox.SandboxRef, id, directory string) error {
	target := (route{Path: "restore-directory"}).
		RejectIf(id == "" || (directory != "" && !absolutePath(directory)), "restore Cloudflare directory", "")
	body := map[string]string{"id": id}
	if directory != "" {
		body["directory"] = directory
	}
	return c.control(ctx, ref, target, body, nil)
}
func (c *Client) DeleteBackup(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	target := (route{Path: "delete-backup"}).RejectIf(id == "", "delete Cloudflare backup", "")
	return c.control(ctx, ref, target, map[string]string{"id": id}, nil)
}

func absolutePath(value string) bool {
	return value != "/" && path.IsAbs(value) && path.Clean(value) == value && !strings.ContainsRune(value, 0)
}
