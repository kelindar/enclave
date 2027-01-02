// Package munito connects Enclave to Munito.
package munito

import (
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/munito/internal/munito"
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
	return func(o *options) { o.Endpoint = url }
}

// WithTemplate selects a sandbox template.
func WithTemplate(name string) Option {
	return func(o *options) { o.Template = Template(name) }
}

// WithOffline disables internet access.
func WithOffline() Option { return func(o *options) { o.Internet = new(false) } }

// WithPersistent requests persistent storage from Munito.
func WithPersistent() Option { return func(o *options) { o.Persistent = new(true) } }

// Template selects a template for one enclave.Create call with enclave.WithTemplate.
func Template(name string) enclave.Template {
	return driver.NewTemplate(native.Provider, "", name)
}

// New configures a Munito provider.
func New(key string, opts ...Option) enclave.Provider {
	return driver.New(native.Provider, options{APIKey: key}, opts, native.New)
}
