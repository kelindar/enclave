package main

import (
	"github.com/kelindar/enclave/driver/upstash"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("UPSTASH_BOX_API_KEY")
	demo.ExitOnError(run.Check(upstash.Config{APIKey: env.Get("UPSTASH_BOX_API_KEY"), BaseURL: env.Get("UPSTASH_BOX_BASE_URL"), Runtime: "node"}.Provider()))
}
