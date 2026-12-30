// Package upstash connects Enclave to Upstash Box.
package upstash

import (
	"context"

	"github.com/kelindar/enclave"
	driver "github.com/kelindar/enclave/internal/driver"
	native "github.com/kelindar/enclave/driver/upstash/internal/upstash"
)

// New uses the default region and runtime.
func New(key string) enclave.Provider { return Config{APIKey: key}.Provider() }

// Config selects a region, runtime or prepared worker snapshot. Headers are
// injected outside the sandbox at creation. Do not mutate them during use.
type Config struct {
	APIKey, BaseURL, Runtime, Snapshot string
	Headers                            map[string]map[string]string
	AllowedDomains                     []string
}

func (c Config) Provider() enclave.Provider {
	p, err := native.New(native.Config{APIKey: c.APIKey, BaseURL: c.BaseURL})
	return driver.Configure(p, err, func(ctx context.Context, name string) (enclave.Ref, error) {
		opts := native.CreateOptions{Name: name, Runtime: c.Runtime, AttachHeaders: c.Headers}
		if c.AllowedDomains != nil {
			opts.NetworkPolicy = &native.NetworkPolicy{Mode: "custom", AllowedDomains: c.AllowedDomains}
		}
		if c.Snapshot != "" {
			return p.CreateFromSnapshot(ctx, c.Snapshot, opts)
		}
		return p.CreateWithOptions(ctx, opts)
	})
}
