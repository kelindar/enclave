package main

import (
	"github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/examples/internal/prreview"
)

func main() {
	prreview.Main("cloudflare-pr", func(env demo.Env) prreview.Sandbox {
		client := demo.ValueOrExit(demo.Cloudflare(env))
		return prreview.Sandbox{Provider: client, RecoveryInput: demo.Name(), Offline: true}
	}, "ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
}
