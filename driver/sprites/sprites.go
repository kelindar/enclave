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

type checkpoint struct{ source, id string }

// Checkpoint selects a persistent fork for one enclave.Create call with enclave.WithTemplate.
// The child inherits the source's idle timeout.
func Checkpoint(sourceName, checkpointID string) enclave.Template {
	return driver.NewTemplate(checkpoint{sourceName, checkpointID})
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
	return driver.Configure(p, err, func(ctx context.Context, opts driver.ProvisionOptions) (enclave.Ref, error) {
		if opts.Template == (enclave.Template{}) {
			return p.CreateWithIdleTimeout(ctx, driver.CreateOptions{RequestID: opts.Name}, opts.IdleTimeout)
		}
		selected, err := driver.TemplateValue[checkpoint](opts.Template)
		if err != nil {
			return enclave.Ref{}, err
		}
		if opts.IdleTimeout != 0 {
			return enclave.Ref{}, driver.Unsupported("override template idle timeout")
		}
		return p.Fork(ctx, selected.source, selected.id, opts.Name)
	})
}

// ResolveName looks up a fresh, never-reused name after an uncertain Create.
// Use the original account and save the verified reference before reopening.
func ResolveName(ctx context.Context, p enclave.Provider, name string) (enclave.Ref, error) {
	binding, err := driver.Bind(p)
	if err != nil {
		return enclave.Ref{}, err
	}
	client, ok := driver.ProviderOf(binding).(*native.Client)
	if !ok {
		return enclave.Ref{}, driver.Unsupported("resolve Sprite name")
	}
	return client.ResolveName(ctx, name)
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
