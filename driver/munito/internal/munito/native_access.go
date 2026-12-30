package munito

import (
	"context"
	"net/http"
	"strconv"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Port describes a listening TCP port; Token is a sandbox-wide secret and not part of SandboxRef.
type Port struct {
	Port      int    `json:"port"`
	URL       string `json:"url,omitempty"`
	Public    bool   `json:"public"`
	Token     string `json:"token,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
}

// ListPorts lists the TCP ports that currently have a listening server.
func (c *Client) ListPorts(ctx context.Context, ref sandbox.SandboxRef) ([]Port, error) {
	return list[Port](ctx, c, sandboxRoute(ref).Append("/ports"), "decode Munito port list", "data", "ports", "items")
}

// GetPort returns the URL, visibility, and sandbox token for port.
func (c *Client) GetPort(ctx context.Context, ref sandbox.SandboxRef, port int) (Port, error) {
	return jsonGet[Port](ctx, c, portRoute(ref, port))
}

// SetPort changes whether a port is public; existing connections stay open.
func (c *Client) SetPort(ctx context.Context, ref sandbox.SandboxRef, port int, public bool) (Port, error) {
	return jsonCall[Port](ctx, c, http.MethodPut, portRoute(ref, port), "encode Munito port update", map[string]bool{"public": public})
}

type expiringAccess struct {
	ExpiresIn int `json:"expires_in,omitempty"`
}

func validExpiration(seconds, maxSeconds int) bool {
	return seconds == 0 || (seconds >= 60 && seconds <= maxSeconds)
}

// SignPortURL creates a browser URL; expiresInSeconds is zero or 60 seconds to seven days.
func (c *Client) SignPortURL(ctx context.Context, ref sandbox.SandboxRef, port, expiresInSeconds int) (Port, error) {
	target := portRoute(ref, port).RejectIf(!validExpiration(expiresInSeconds, 7*24*60*60),
		"sign Munito port URL", "expires in must be zero or between 60 seconds and 7 days").Append("/url")
	return jsonCall[Port](ctx, c, http.MethodPost, target, "encode Munito port URL", expiringAccess{ExpiresIn: expiresInSeconds})
}

// SSHInfo describes the SSH endpoint and accepted public keys; Command is a short-lived secret.
type SSHInfo struct {
	Command   string   `json:"command,omitempty"`
	Host      string   `json:"host,omitempty"`
	Port      int      `json:"port,omitempty"`
	User      string   `json:"user,omitempty"`
	Username  string   `json:"username,omitempty"`
	HostKey   string   `json:"host_key,omitempty"`
	Keys      []string `json:"keys,omitempty"`
	ExpiresAt int64    `json:"expires_at,omitempty"`
}

// GetSSH returns the SSH endpoint and configured public keys without opening a local connection.
func (c *Client) GetSSH(ctx context.Context, ref sandbox.SandboxRef) (SSHInfo, error) {
	return jsonGet[SSHInfo](ctx, c, sandboxRoute(ref).Append("/ssh"))
}

// CreateSSHAccess mints a temporary SSH credential; expiresInSeconds is zero or 60 seconds to 24 hours.
func (c *Client) CreateSSHAccess(ctx context.Context, ref sandbox.SandboxRef, expiresInSeconds int) (SSHInfo, error) {
	target := sandboxRoute(ref).RejectIf(!validExpiration(expiresInSeconds, 24*60*60),
		"create Munito SSH access", "expires in must be zero or between 60 seconds and 24 hours").Append("/ssh/access")
	return jsonCall[SSHInfo](ctx, c, http.MethodPost, target, "encode Munito SSH access", expiringAccess{ExpiresIn: expiresInSeconds})
}

// SetSSHKeys replaces authorized SSH keys; an empty slice removes keys but does not revoke minted access.
func (c *Client) SetSSHKeys(ctx context.Context, ref sandbox.SandboxRef, keys []string) (SSHInfo, error) {
	return jsonCall[SSHInfo](ctx, c, http.MethodPut, sandboxRoute(ref).Append("/ssh"), "encode Munito SSH keys", map[string][]string{"keys": keys})
}

func portRoute(ref sandbox.SandboxRef, port int) route {
	return sandboxRoute(ref).RejectIf(port < 1 || port > 65535, "route Munito port", "port must be between 1 and 65535").
		Append("/ports/" + strconv.Itoa(port))
}
