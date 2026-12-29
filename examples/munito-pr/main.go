package main

import (
	"context"
	"crypto/rand"

	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/munito"
)

func main() {
	prreview.Main("munito-pr", func(env demo.Env) prreview.Sandbox {
		client := demo.ValueOrExit(demo.Munito(env))
		name := rand.Text()
		return prreview.Sandbox{
			Provider:      client,
			RecoveryInput: name,
			Offline:       true,
			Create: func(ctx context.Context) (sandbox.SandboxRef, error) {
				return client.CreateWithOptions(ctx, munito.CreateOptions{
					RequestID: name, Template: env.Get("MUNITO_GO_TEMPLATE"), Internet: new(false),
				})
			},
		}
	}, "MUNITO_API_KEY", "MUNITO_GO_TEMPLATE")
}
