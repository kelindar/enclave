package main

import "github.com/kelindar/enclave/internal/qualification/internal/demo"

func main() {
	env := demo.MustLoadEnv("ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
	client := demo.ValueOrExit(demo.Cloudflare(env))
	demo.ExitOnError(demo.Run(client, demo.Name(), nil))
}
