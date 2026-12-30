// Package sprites connects Enclave to Fly.io Sprites.
package sprites

import (
	"context"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/sprites/internal/sprites"
	driver "github.com/kelindar/enclave/internal/driver"
)

// New configures a Sprites account. Create and Open in enclave report configuration errors.
func New(token string) enclave.Provider {
	p, err := native.New(native.Config{Token: token})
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
