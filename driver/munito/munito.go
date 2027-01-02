// Package munito connects Enclave to Munito.
package munito

import (
	"cmp"
	"context"
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/munito/internal/munito"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures New. HTTP options do not affect WebSocket connections.
type Option func(*options)

type options struct {
	native.Config
	create   native.CreateOptions
	template enclave.Template
}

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
	return func(o *options) { o.template = Template(name) }
}

// WithOffline disables internet access.
func WithOffline() Option { return func(o *options) { o.create.Internet = new(false) } }

// WithPersistent requests persistent storage from Munito.
func WithPersistent() Option { return func(o *options) { o.create.Persistent = new(true) } }

type template string

// Template selects a template for one enclave.Create call with enclave.WithTemplate.
func Template(name string) enclave.Template {
	return driver.NewTemplate(template(name))
}

// New configures a Munito provider.
func New(key string, opts ...Option) enclave.Provider {
	o := options{Config: native.Config{APIKey: key}}
	for _, apply := range opts {
		if apply == nil {
			return driver.Configure(nil, driver.Invalid("nil munito option"), nil)
		}
		apply(&o)
	}
	p, err := native.New(o.Config)
	return driver.Configure(p, err, func(ctx context.Context, opts driver.ProvisionOptions) (enclave.Ref, error) {
		opts.WarnIdleTimeout(ctx)
		req := o.create
		if source := cmp.Or(opts.Template, o.template); source != (enclave.Template{}) {
			selected, err := driver.TemplateValue[template](source)
			if err != nil {
				return enclave.Ref{}, err
			}
			if selected == "" {
				return enclave.Ref{}, driver.Invalid("select Munito template")
			}
			req.Template = string(selected)
		}
		req.RequestID = opts.Name
		req.Metadata = map[string]string{"enclave_request_id": opts.Name}
		return p.CreateWithOptions(ctx, req)
	})
}
