package main

import (
	"context"

	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/upstash"
)

func main() {
	env := demo.MustLoadEnv("UPSTASH_BOX_API_KEY")
	client := demo.ValueOrExit(demo.Upstash(env))
	name := demo.Name()
	demo.ExitOnError(demo.Run(client, name, func(ctx context.Context) (sandbox.SandboxRef, error) {
		return client.CreateWithOptions(ctx, upstash.CreateOptions{Name: name, Runtime: "node"})
	}))
}
