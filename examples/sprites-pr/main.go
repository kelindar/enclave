package main

import (
	"context"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("sprites-pr", func(env demo.Env) prreview.Sandbox {
		return prreview.Sandbox{Provider: sprites.New(env.Get("SPRITES_TOKEN")), Configure: func(ctx context.Context, box *enclave.Sandbox) error {
			return sprites.AllowDomains(ctx, box, prreview.GoModuleHosts())
		}, RecoveryInput: demo.Name()}
	}, "SPRITES_TOKEN")
}
