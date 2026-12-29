package main

import (
	"context"

	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/upstash"
)

func main() {
	prreview.Main("upstash-pr", func(env demo.Env) prreview.Sandbox {
		client := demo.ValueOrExit(demo.Upstash(env))
		name := demo.Name()
		return prreview.Sandbox{
			Provider:      client,
			RecoveryInput: name,
			Workspace:     "/workspace/home",
			Create: func(ctx context.Context) (sandbox.SandboxRef, error) {
				return client.CreateWithOptions(ctx, upstash.CreateOptions{
					Name: name, Runtime: "golang",
					NetworkPolicy: &upstash.NetworkPolicy{Mode: "custom", AllowedDomains: prreview.GoModuleHosts()},
				})
			},
		}
	}, "UPSTASH_BOX_API_KEY")
}
