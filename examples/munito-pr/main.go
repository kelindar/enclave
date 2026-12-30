package main

import (
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/examples/internal/prreview"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	prreview.Main("munito-pr", func(env demo.Env) prreview.Sandbox {
		provider := munito.New(env.Get("MUNITO_API_KEY"),
			munito.WithEndpoint(env.Get("MUNITO_ENDPOINT")),
			munito.WithTemplate(env.Get("MUNITO_GO_TEMPLATE")), munito.WithOffline())
		return prreview.Sandbox{
			Provider:      provider,
			RecoveryInput: demo.Name(),
			Offline:       true,
		}
	}, "MUNITO_API_KEY", "MUNITO_GO_TEMPLATE")
}
