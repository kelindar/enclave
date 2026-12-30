package main

import (
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("munito-pr", func(env demo.Env) prreview.Sandbox {
		config := munito.Config{
			APIKey:   env.Get("MUNITO_API_KEY"),
			Endpoint: env.Get("MUNITO_ENDPOINT"),
			Template: env.Get("MUNITO_GO_TEMPLATE"),
			Offline:  true,
		}
		return prreview.Sandbox{
			Provider:      config.Provider(),
			RecoveryInput: demo.Name(),
			Offline:       true,
		}
	}, "MUNITO_API_KEY", "MUNITO_GO_TEMPLATE")
}
