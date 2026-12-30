package main

import (
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("upstash-pr", func(env demo.Env) prreview.Sandbox {
		config := upstash.Config{
			APIKey:         env.Get("UPSTASH_BOX_API_KEY"),
			BaseURL:        env.Get("UPSTASH_BOX_BASE_URL"),
			Runtime:        "golang",
			AllowedDomains: prreview.GoModuleHosts(),
		}
		return prreview.Sandbox{
			Provider:      config.Provider(),
			RecoveryInput: demo.Name(),
			Workspace:     "/workspace/home",
		}
	}, "UPSTASH_BOX_API_KEY")
}
