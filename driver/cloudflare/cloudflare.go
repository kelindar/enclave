// Package cloudflare connects Enclave to the Cloudflare sandbox bridge.
package cloudflare

import (
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures New. HTTP options do not affect WebSocket connections.
type Option func(*options)

type options native.Config

// WithHTTPClient supplies the HTTP client for API requests.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.HTTPClient = client }
}

// New configures a Cloudflare bridge provider.
func New(endpoint, token string, opts ...Option) enclave.Provider {
	return driver.New("cloudflare", options{Endpoint: endpoint, Authenticate: func(r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}}, opts, options.connect)
}

func (o options) connect() enclave.Provider {
	p, err := native.New(native.Config(o))
	return driver.Configure(p, err, nil)
}
