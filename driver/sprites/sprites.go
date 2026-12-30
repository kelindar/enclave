// Package sprites connects Enclave to Fly.io Sprites.
package sprites

import (
	"context"
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/sprites/internal/sprites"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures New. HTTP options do not affect WebSocket connections.
type Option func(*options)

type options struct {
	native.Config
}

// WithHTTPClient supplies the HTTP client for API requests.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.HTTPClient = client }
}

// WithEndpoint overrides the default API endpoint.
func WithEndpoint(url string) Option {
	return func(o *options) { o.Endpoint = url }
}

// New configures a Sprites provider.
func New(token string, opts ...Option) enclave.Provider {
	o := options{Config: native.Config{Token: token}}
	for _, apply := range opts {
		if apply == nil {
			return driver.Configure(nil, driver.Invalid("nil sprites option"), nil)
		}
		apply(&o)
	}
	p, err := native.New(o.Config)
	return driver.Configure(p, err, nil)
}

// AllowDomains replaces a Sprite's network policy with the specified allow rules.
func AllowDomains(ctx context.Context, box *enclave.Sandbox, hosts []string) error {
	if box == nil || len(hosts) == 0 {
		return driver.Invalid("set allowed domains")
	}
	p, ok := driver.ProviderOf(box).(*native.Client)
	if !ok {
		return driver.Unsupported("set allowed domains")
	}
	var policy native.NetworkPolicy
	for _, host := range hosts {
		policy.Rules = append(policy.Rules, native.NetworkPolicyRule{Domain: host, Action: "allow"})
	}
	return p.SetNetworkPolicy(ctx, box.Ref(), policy)
}
