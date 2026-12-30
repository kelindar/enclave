package main

import (
	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("cloudflare-pr", func(env demo.Env) prreview.Sandbox {
		return prreview.Sandbox{Provider: cloudflare.New(env.Get("ENCLAVE_CLOUDFLARE_URL"), env.Get("ENCLAVE_CLOUDFLARE_TOKEN")), RecoveryInput: demo.Name(), Offline: true}
	}, "ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
}
