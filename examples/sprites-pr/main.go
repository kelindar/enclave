package main

import (
	"context"

	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/sprites"
)

func main() {
	prreview.Main("sprites-pr", func(env demo.Env) prreview.Sandbox {
		client := demo.ValueOrExit(demo.Sprites(env))
		var policy sprites.NetworkPolicy
		for _, host := range prreview.GoModuleHosts() {
			policy.Rules = append(policy.Rules, sprites.NetworkPolicyRule{Domain: host, Action: "allow"})
		}
		return prreview.Sandbox{
			Provider:      client,
			RecoveryInput: demo.ValueOrExit(sprites.NewName("enclave-pr")),
			Configure: func(ctx context.Context, ref sandbox.SandboxRef) error {
				return client.SetNetworkPolicy(ctx, ref, policy)
			},
		}
	}, "SPRITES_TOKEN")
}
