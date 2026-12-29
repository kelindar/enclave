package main

import (
	"context"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/internal/demo"
	"github.com/kelindar/enclave/internal/upstash"
)

func main() {
	env := demo.MustLoadEnv("UPSTASH_BOX_API_KEY")
	client := demo.ValueOrExit(demo.Upstash(env))
	name := demo.Name()
	demo.ExitOnError(demo.Run(client, name, func(ctx context.Context) (sandbox.SandboxRef, error) {
		return client.CreateWithOptions(ctx, upstash.CreateOptions{Name: name, Runtime: "node"})
	}))
}
