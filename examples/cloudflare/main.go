package main

import (
	"github.com/kelindar/enclave/driver/cloudflare"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
	demo.ExitOnError(run.Check(cloudflare.New(env.Get("ENCLAVE_CLOUDFLARE_URL"), env.Get("ENCLAVE_CLOUDFLARE_TOKEN"))))
}
