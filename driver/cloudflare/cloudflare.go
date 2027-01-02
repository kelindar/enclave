// Package cloudflare connects Enclave to the Cloudflare sandbox bridge.
package cloudflare

import (
	"context"
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare"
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

// New configures a Cloudflare bridge provider.
func New(endpoint, token string, opts ...Option) enclave.Provider {
	o := options{Config: native.Config{Endpoint: endpoint, Authenticate: func(r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}}}
	for _, apply := range opts {
		if apply == nil {
			return driver.Configure(nil, driver.Invalid("nil cloudflare option"), nil)
		}
		apply(&o)
	}
	p, err := native.New(o.Config)
	return driver.Configure(p, err, func(ctx context.Context, opts driver.ProvisionOptions) (enclave.Ref, error) {
		if opts.Template != (enclave.Template{}) {
			return enclave.Ref{}, driver.Unsupported("create from template")
		}
		return p.CreateWithIdleTimeout(ctx, driver.CreateOptions{RequestID: opts.Name}, opts.IdleTimeout)
	})
}
