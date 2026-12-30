package sprites

import (
	"context"
	"errors"
	"net/http"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
	fly "github.com/superfly/sprites-go"
)

type ListOptions struct {
	Prefix string
	Limit  int
	Cursor string
}

type SpriteInfo struct {
	Ref    sandbox.SandboxRef
	Status sandbox.Status
	Region string
}

type Page struct {
	Sprites    []SpriteInfo
	NextCursor string
}

// ListSprites uses the official SDK's read-only management operation. The
// SDK gets a private HTTP client copy because its constructor wraps Transport.
func (c *Client) ListSprites(ctx context.Context, opts ListOptions) (Page, error) {
	if opts.Limit < 0 {
		return Page{}, httpwire.Invalid("list Sprites")
	}
	var requestID string
	client := c.http
	callerTransport := client.Transport
	if callerTransport == nil {
		callerTransport = http.DefaultTransport
	}
	client.Transport = httpwire.RoundTripper(func(req *http.Request) (*http.Response, error) {
		if err := httpwire.Authenticate(req, c.auth, "authenticate Sprite listing"); err != nil {
			return nil, err
		}
		response, err := callerTransport.RoundTrip(req)
		if response != nil {
			requestID = response.Header.Get("X-Request-ID")
		}
		return response, err
	})
	sdk := fly.New(c.token, fly.WithBaseURL(c.endpoint), fly.WithHTTPClient(&client))
	upstream, err := sdk.ListSprites(ctx, &fly.ListOptions{Prefix: opts.Prefix, MaxResults: opts.Limit, ContinuationToken: opts.Cursor})
	if err != nil {
		var failure *sandbox.Error
		if errors.As(err, &failure) {
			return Page{}, failure
		}
		category := sandbox.ErrTemporary
		var api *fly.APIError
		if errors.As(err, &api) {
			switch api.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden:
				category = sandbox.ErrAuth
			case http.StatusTooManyRequests:
				category = sandbox.ErrRateLimit
			case http.StatusBadRequest:
				category = sandbox.ErrInvalid
			}
		}
		return Page{}, &sandbox.Error{Op: "list Sprites", Kind: category, RequestID: requestID, Cause: err}
	}
	page := Page{NextCursor: upstream.NextContinuationToken}
	for _, sprite := range upstream.Sprites {
		if !validID(sprite.ID) || !validName(sprite.Name) {
			return Page{}, &sandbox.Error{Op: "decode Sprite listing identity", Kind: sandbox.ErrTemporary}
		}
		page.Sprites = append(page.Sprites, SpriteInfo{
			Ref:    sandbox.SandboxRef{Provider: provider, ID: sprite.ID, Name: sprite.Name},
			Status: statusFor(sprite.Status),
			Region: sprite.PrimaryRegion,
		})
	}
	return page, nil
}

// ResolveName looks up a caller-persisted name after a lost Create response.
// Persist the returned ID before mutating the Sprite.
func (c *Client) ResolveName(ctx context.Context, name string) (sandbox.SandboxRef, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return sandbox.SandboxRef{}, httpwire.Invalid("resolve Sprite name")
	}
	recovery := sandbox.SandboxRef{Provider: provider, Name: name}
	sprite, requestID, err := c.lookup(ctx, name)
	if err != nil {
		return recovery, err
	}
	if !validID(sprite.ID) || !validName(sprite.Name) || sprite.Name != name {
		return recovery, &sandbox.Error{Op: "validate Sprite resource", Kind: sandbox.ErrStale, Outcome: sandbox.Rejected, RequestID: requestID}
	}
	return sprite.ref(), nil
}

type URLAuth string

const (
	SpriteURLAuth URLAuth = "sprite"
	PublicURLAuth URLAuth = "public"
)

type URLSettings struct {
	Auth URLAuth `json:"auth"`
}

// UpdateOptions replaces only values supplied by the caller. An empty Labels
// slice clears existing labels. A nil URLSettings leaves access unchanged.
type UpdateOptions struct {
	Labels      *[]string    `json:"labels,omitempty"`
	URLSettings *URLSettings `json:"url_settings,omitempty"`
}

// GetURL returns the Sprite's HTTPS address and current URL access setting
// through management lookup. It does not make a request to the application.
func (c *Client) GetURL(ctx context.Context, ref sandbox.SandboxRef) (string, *URLSettings, error) {
	sprite, err := c.lookupRef(ctx, ref, "get Sprite URL")
	if err != nil {
		return "", nil, err
	}
	return sprite.URL, sprite.URLSettings, nil
}

func (c *Client) Update(ctx context.Context, ref sandbox.SandboxRef, opts UpdateOptions) error {
	const op = "update Sprite"
	invalid := (opts.Labels == nil && opts.URLSettings == nil) ||
		(opts.URLSettings != nil && opts.URLSettings.Auth != SpriteURLAuth && opts.URLSettings.Auth != PublicURLAuth)
	target := c.verifyRoute(ctx, ref, (route{}).RejectIf(invalid, op, ""), op)
	if opts.Labels != nil && *opts.Labels == nil {
		opts.Labels = &[]string{}
	}
	return httpwire.DiscardReply(c.requestJSON(ctx, http.MethodPut, target, opts, op))
}

// NetworkPolicyRule is one Sprites egress rule. Action is normally "allow"
// or "deny"; the provider remains the authority for validating rule values.
type NetworkPolicyRule fly.NetworkPolicyRule

// NetworkPolicy is the native Sprites network policy.
type NetworkPolicy struct {
	Rules []NetworkPolicyRule `json:"rules"`
}

// PrivilegesPolicy configures Linux capability and device restrictions.
type PrivilegesPolicy struct {
	Devices         []string `json:"devices,omitempty"`
	NoNewPrivileges bool     `json:"noNewPrivileges"`
	Profile         string   `json:"profile,omitempty"`
}

// MemoryPolicy configures the Sprite memory limit and autoscaling behavior.
type MemoryPolicy struct {
	LimitMB   int  `json:"limit_mb"`
	Autoscale bool `json:"autoscale"`
}

// ResourcesPolicy is the currently documented native resource policy.
type ResourcesPolicy struct {
	Memory MemoryPolicy `json:"memory"`
}

// GetNetworkPolicy returns the current egress policy without waking or
// mutating the Sprite beyond the identity lookup required by name routing.
func (c *Client) GetNetworkPolicy(ctx context.Context, ref sandbox.SandboxRef) (NetworkPolicy, error) {
	return jsonValue[NetworkPolicy](ctx, c, ref, http.MethodGet, route{Path: "/policy/network"}, "get Sprite network policy", nil)
}

// SetNetworkPolicy replaces the native egress policy.
func (c *Client) SetNetworkPolicy(ctx context.Context, ref sandbox.SandboxRef, policy NetworkPolicy) error {
	return c.jsonCall(ctx, ref, http.MethodPost, route{Path: "/policy/network"}, policy, "set Sprite network policy", nil)
}

// UpdateNetworkPolicy is an alias matching the official SDK's method name.
func (c *Client) UpdateNetworkPolicy(ctx context.Context, ref sandbox.SandboxRef, policy NetworkPolicy) error {
	return c.SetNetworkPolicy(ctx, ref, policy)
}

// GetPrivilegesPolicy returns the current capability/device policy.
func (c *Client) GetPrivilegesPolicy(ctx context.Context, ref sandbox.SandboxRef) (PrivilegesPolicy, error) {
	return jsonValue[PrivilegesPolicy](ctx, c, ref, http.MethodGet, route{Path: "/policy/privileges"}, "get Sprite privileges policy", nil)
}

// SetPrivilegesPolicy replaces the capability/device policy.
func (c *Client) SetPrivilegesPolicy(ctx context.Context, ref sandbox.SandboxRef, policy PrivilegesPolicy) error {
	return c.jsonCall(ctx, ref, http.MethodPost, route{Path: "/policy/privileges"}, policy, "set Sprite privileges policy", nil)
}

// DeletePrivilegesPolicy removes the explicit privileges policy, returning
// the Sprite to the provider's default policy.
func (c *Client) DeletePrivilegesPolicy(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.jsonCall(ctx, ref, http.MethodDelete, route{Path: "/policy/privileges"}, nil, "delete Sprite privileges policy", nil)
}

// GetResourcesPolicy returns the current memory resource policy.
func (c *Client) GetResourcesPolicy(ctx context.Context, ref sandbox.SandboxRef) (ResourcesPolicy, error) {
	return jsonValue[ResourcesPolicy](ctx, c, ref, http.MethodGet, route{Path: "/policy/resources"}, "get Sprite resources policy", nil)
}

// SetResourcesPolicy replaces the memory resource policy.
func (c *Client) SetResourcesPolicy(ctx context.Context, ref sandbox.SandboxRef, policy ResourcesPolicy) error {
	return c.jsonCall(ctx, ref, http.MethodPost, route{Path: "/policy/resources"}, policy, "set Sprite resources policy", nil)
}

// DeleteResourcesPolicy removes the explicit resource policy.
func (c *Client) DeleteResourcesPolicy(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.jsonCall(ctx, ref, http.MethodDelete, route{Path: "/policy/resources"}, nil, "delete Sprite resources policy", nil)
}
