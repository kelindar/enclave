package upstash

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

type BoxInfo struct {
	Ref    sandbox.SandboxRef
	Status sandbox.Status
}

func (c *Client) ListBoxes(ctx context.Context, label string) ([]BoxInfo, error) {
	query := url.Values{}
	httpwire.SetQueryValue(query, "label", label)
	target := (route{Path: "/v2/box"}).WithQuery(query)
	boxes, err := boxValue[[]boxData](c, ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	result := make([]BoxInfo, 0, len(boxes))
	for _, box := range boxes {
		info, err := boxInfo(box)
		if err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	return result, nil
}
func (c *Client) ResolveName(ctx context.Context, name string) (sandbox.SandboxRef, error) {
	const op = "lookup Upstash Box name"
	target := route{Path: "/v2/box/" + pathID(name)}.RejectIf(strings.TrimSpace(name) == "" || !httpwire.ValidSegment(name), op, "")
	data, err := boxValue[boxData](c, ctx, http.MethodGet, target, nil)
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	if data.Name != name {
		return sandbox.SandboxRef{}, &sandbox.Error{Op: op, Kind: sandbox.ErrStale}
	}
	info, err := boxInfo(data)
	return info.Ref, err
}
func boxInfo(data boxData) (BoxInfo, error) {
	ref := data.ref()
	if err := sandbox.ValidateRef(ref, Provider); err != nil {
		return BoxInfo{}, &sandbox.Error{Op: "decode Upstash Box identity", Kind: sandbox.ErrTemporary}
	}
	return BoxInfo{Ref: ref, Status: statusFor(data.Status)}, nil
}

type FileEntry struct {
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	IsDirectory bool      `json:"is_dir"`
	Modified    time.Time `json:"mod_time"`
}
type FileStat struct {
	Type     string    `json:"type"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"mod_time"`
	Inode    uint64    `json:"inode"`
	Version  string    `json:"version"`
}

func (c *Client) ListFiles(ctx context.Context, ref sandbox.SandboxRef, folder string) ([]FileEntry, error) {
	query := url.Values{}
	var validation error
	if folder != "" {
		var resolved string
		resolved, validation = resolvePath(folder)
		query.Set("folder", resolved)
	}
	target := boxRoute(ref, validation).Append("/files/list").WithQuery(query)
	response, err := boxValue[struct {
		Files []FileEntry `json:"files"`
	}](c, ctx, http.MethodGet, target, nil)
	return response.Files, err
}
func (c *Client) StatFile(ctx context.Context, ref sandbox.SandboxRef, file string, follow bool) (FileStat, error) {
	resolved, err := resolvePath(file)
	query := url.Values{"path": {resolved}}
	httpwire.SetQueryFlag(query, "follow", follow)
	return boxValue[FileStat](c, ctx, http.MethodGet, boxRoute(ref, err).Append("/files/stat").WithQuery(query), nil)
}
func (c *Client) Mkdir(ctx context.Context, ref sandbox.SandboxRef, file string, parents bool) error {
	path, err := resolvePath(file)
	return c.doJSON(ctx, http.MethodPost, boxRoute(ref, err).Append("/files/mkdir"), map[string]any{"path": path, "parents": parents}, nil)
}
func (c *Client) RenameFile(ctx context.Context, ref sandbox.SandboxRef, from, to string) error {
	source, sourceErr := resolvePath(from)
	destination, destErr := resolvePath(to)
	target := boxRoute(ref, sourceErr, destErr).Append("/files/rename")
	return c.doJSON(ctx, http.MethodPost, target, map[string]string{"from": source, "to": destination}, nil)
}
func (c *Client) RemoveFile(ctx context.Context, ref sandbox.SandboxRef, file string, recursive bool) error {
	path, err := resolvePath(file)
	return c.doJSON(ctx, http.MethodPost, boxRoute(ref, err).Append("/files/remove"), map[string]any{"path": path, "recursive": recursive}, nil)
}
func (c *Client) UpdateNetworkPolicy(ctx context.Context, ref sandbox.SandboxRef, policy NetworkPolicy) error {
	return c.doJSON(ctx, http.MethodPut, boxRoute(ref, validatePolicy(&policy)).Append("/config/network-policy"), policy, nil)
}
func validatePolicy(policy *NetworkPolicy) error {
	if policy == nil {
		return nil
	}
	switch policy.Mode {
	case "custom":
		return nil
	case "allow-all", "deny-all":
		if len(policy.AllowedDomains) == 0 && len(policy.AllowedCIDRs) == 0 && len(policy.DeniedCIDRs) == 0 {
			return nil
		}
	}
	return httpwire.Invalid("validate Upstash network policy")
}

type route = httpwire.Route

func boxRoute(ref sandbox.SandboxRef, validation ...error) route {
	target := route{Path: "/v2/box/" + pathID(ref.ID)}
	for _, err := range validation {
		target = target.Check(err)
	}
	return target.Check(sandbox.ValidateRef(ref, Provider))
}
func boxValue[T any](c *Client, ctx context.Context, method string, target route, input any) (T, error) {
	var value T
	err := c.doJSON(ctx, method, target, input, &value)
	return value, err
}
