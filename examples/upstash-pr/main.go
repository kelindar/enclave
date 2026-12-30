package main

import (
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("upstash-pr", func(env demo.Env) prreview.Sandbox {
		provider := upstash.New(env.Get("UPSTASH_BOX_API_KEY"),
			upstash.WithEndpoint(env.Get("UPSTASH_BOX_BASE_URL")), upstash.WithRuntime("golang"),
			upstash.WithAllowedDomains(prreview.GoModuleHosts()...))
		return prreview.Sandbox{
			Provider:      provider,
			RecoveryInput: demo.Name(),
			Workspace:     "/workspace/home",
		}
	}, "UPSTASH_BOX_API_KEY")
}
