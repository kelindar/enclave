// Package upstash connects Enclave to Upstash Box.
package upstash

import (
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/upstash/internal/upstash"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures New. HTTP options do not affect WebSocket connections.
type Option func(*options)

type options = native.Config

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
	return func(o *options) { o.Runtime = runtime }
}

// WithSnapshot restores new boxes from the specified snapshot.
func WithSnapshot(id string) Option { return func(o *options) { o.Snapshot = id } }

// WithHeaders injects headers outside the sandbox. Keep the map immutable.
func WithHeaders(headers map[string]map[string]string) Option {
	return func(o *options) { o.AttachHeaders = headers }
}

// WithAllowedDomains restricts outbound traffic to the listed domains.
func WithAllowedDomains(hosts ...string) Option {
	return func(o *options) {
		o.NetworkPolicy = &native.NetworkPolicy{Mode: "custom", AllowedDomains: hosts}
	}
}

// Snapshot selects a snapshot for one enclave.Create call with enclave.WithTemplate.
func Snapshot(id string) enclave.Template {
	return driver.NewTemplate(native.Provider, "", id)
}

// New configures an Upstash Box provider.
func New(key string, opts ...Option) enclave.Provider {
	return driver.New(native.Provider, options{APIKey: key}, opts, native.New)
}
