package main

import (
	"context"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"github.com/kelindar/enclave/driver/upstash/internal/upstash"
)

func main() {
	env := demo.MustLoadEnv("UPSTASH_BOX_API_KEY")
	client := demo.ValueOrExit(newClient(env))
	name := demo.Name()
	demo.ExitOnError(demo.Run(client, name, func(ctx context.Context) (sandbox.SandboxRef, error) {
		return client.CreateWithOptions(ctx, upstash.CreateOptions{Name: name, Runtime: "node"})
	}))
}

func newClient(env demo.Env) (*upstash.Client, error) {
	return upstash.New(upstash.Config{APIKey: env.Get("UPSTASH_BOX_API_KEY"), BaseURL: env.Get("UPSTASH_BOX_BASE_URL")})
}
