package main

import (
	"github.com/kelindar/enclave/driver/upstash"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("UPSTASH_BOX_API_KEY")
	demo.ExitOnError(run.Check(upstash.New(env.Get("UPSTASH_BOX_API_KEY"), upstash.WithEndpoint(env.Get("UPSTASH_BOX_BASE_URL")), upstash.WithRuntime("node"))))
}
