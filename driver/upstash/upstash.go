// Package upstash connects Enclave to Upstash Box.
package upstash

import (
	"context"
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/upstash/internal/upstash"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures New. HTTP options do not affect WebSocket connections.
type Option func(*options)

type options struct {
	native.Config
	create   native.CreateOptions
	snapshot string
}

// WithHTTPClient supplies the HTTP client for API requests.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.HTTPClient = client }
}

// WithEndpoint overrides the default API endpoint.
func WithEndpoint(url string) Option {
	return func(o *options) { o.BaseURL = url }
}

// WithRuntime selects the runtime for a new box.
func WithRuntime(runtime string) Option {
	return func(o *options) { o.create.Runtime = runtime }
}

// WithSnapshot restores new boxes from the specified snapshot.
func WithSnapshot(id string) Option { return func(o *options) { o.snapshot = id } }

// WithHeaders injects headers outside the sandbox. Keep the map immutable.
func WithHeaders(headers map[string]map[string]string) Option {
	return func(o *options) { o.create.AttachHeaders = headers }
}

// WithAllowedDomains restricts outbound traffic to the listed domains.
func WithAllowedDomains(hosts ...string) Option {
	return func(o *options) {
		o.create.NetworkPolicy = &native.NetworkPolicy{Mode: "custom", AllowedDomains: hosts}
	}
}

// New configures an Upstash Box provider.
func New(key string, opts ...Option) enclave.Provider {
	o := options{Config: native.Config{APIKey: key}}
	for _, apply := range opts {
		if apply == nil {
			return driver.Configure(nil, driver.Invalid("nil upstash option"), nil)
		}
		apply(&o)
	}
	p, err := native.New(o.Config)
	return driver.Configure(p, err, func(ctx context.Context, name string) (enclave.Ref, error) {
		req := o.create
		req.Name = name
		if o.snapshot != "" {
			return p.CreateFromSnapshot(ctx, o.snapshot, req)
		}
		return p.CreateWithOptions(ctx, req)
	})
}
