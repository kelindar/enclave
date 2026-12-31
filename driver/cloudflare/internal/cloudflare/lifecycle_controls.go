package cloudflare

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

type Snapshot struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Size int64  `json:"size"`
}
type StartOptions struct {
	Image          string   `json:"image,omitempty"`
	Entrypoint     []string `json:"entrypoint,omitempty"`
	Internet       *bool    `json:"enable_internet,omitempty"`
	InactivityMS   int64    `json:"inactivity_ms,omitempty"`
	NetworkProfile string   `json:"network_profile,omitempty"`
}

func (c *Client) Start(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.StartWithOptions(ctx, ref, StartOptions{})
}
func (c *Client) StartWithOptions(ctx context.Context, ref sandbox.SandboxRef, options StartOptions) error {
	target := (route{Path: "start"}).
		RejectIf(options.InactivityMS < 0 || options.InactivityMS > 6*60*60*1000, "validate Cloudflare inactivity timeout", "")
	return c.control(ctx, ref, target, options, nil)
}
func (c *Client) Stop(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.control(ctx, ref, route{Path: "stop"}, struct{}{}, nil)
}
func validTimeout(timeout time.Duration) bool {
	return timeout > 0 && timeout <= 6*time.Hour && timeout%time.Millisecond == 0
}

func (c *Client) SetInactivityTimeout(ctx context.Context, ref sandbox.SandboxRef, timeout time.Duration) error {
	target := sandboxRoute(ref).Append("/inactivity").RejectIf(!validTimeout(timeout), "set Cloudflare inactivity timeout", "")
	return c.setInactivity(ctx, c.requireRoute(ctx, target, "inactivity"), timeout)
}

func (c *Client) setInactivity(ctx context.Context, target route, timeout time.Duration) error {
	return c.json(ctx, http.MethodPost, target, map[string]int64{"timeout_ms": timeout.Milliseconds()}, nil)
}
func (c *Client) PreviewURL(ctx context.Context, ref sandbox.SandboxRef, port uint16) (*url.URL, error) {
	validation := (route{}).RejectIf(port == 0, "resolve Cloudflare preview", "")
	target := sandboxRouteAfter(ref, validation.Err).Append("/preview").WithQuery(url.Values{"port": {strconv.Itoa(int(port))}})
	target = c.requireRoute(ctx, target, "previews")
	var preview struct {
		URL string `json:"url"`
	}
	if err := c.json(ctx, http.MethodGet, target, nil, &preview); err != nil {
		return nil, err
	}
	address, err := url.Parse(preview.URL)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return nil, &sandbox.Error{Op: "decode Cloudflare preview URL", Kind: sandbox.ErrTemporary}
	}
	return address, nil
}
func (c *Client) Snapshot(ctx context.Context, ref sandbox.SandboxRef, name string) (Snapshot, error) {
	return controlValue[Snapshot](c, ctx, ref, route{Path: "snapshot"}, struct {
		Name string `json:"name,omitempty"`
	}{Name: name})
}
func (c *Client) Restore(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	target := (route{Path: "restore"}).RejectIf(id == "", "restore Cloudflare snapshot", "")
	return c.control(ctx, ref, target, map[string]string{"id": id}, nil)
}
func controlValue[T any](c *Client, ctx context.Context, ref sandbox.SandboxRef, operation route, input any) (T, error) {
	var result T
	err := c.control(ctx, ref, operation, input, &result)
	return result, err
}
func (c *Client) control(ctx context.Context, ref sandbox.SandboxRef, operation route, input, output any) error {
	target := sandboxRouteAfter(ref, operation.Err).Append("/" + operation.Path)
	target = c.requireRoute(ctx, target, operation.Path)
	return c.json(ctx, http.MethodPost, target, input, output)
}
