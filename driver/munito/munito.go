// Package munito connects Enclave to Munito.
package munito

import (
	"context"

	"github.com/kelindar/enclave"
	driver "github.com/kelindar/enclave/internal/driver"
	native "github.com/kelindar/enclave/driver/munito/internal/munito"
)

// New uses the default endpoint and template.
func New(key string) enclave.Provider { return Config{APIKey: key}.Provider() }

// Config selects the endpoint and template for new workspaces.
type Config struct {
	APIKey, Endpoint, Template string
	Offline, Persistent        bool
}

func (c Config) Provider() enclave.Provider {
	p, err := native.New(native.Config{APIKey: c.APIKey, Endpoint: c.Endpoint})
	return driver.Configure(p, err, func(ctx context.Context, name string) (enclave.Ref, error) {
		opts := native.CreateOptions{RequestID: name, Template: c.Template, Metadata: map[string]string{"enclave_request_id": name}}
		if c.Offline {
			opts.Internet = new(false)
		}
		if c.Persistent {
			opts.Persistent = new(true)
		}
		return p.CreateWithOptions(ctx, opts)
	})
}
