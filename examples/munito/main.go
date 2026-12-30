package main

import (
	"github.com/kelindar/enclave/driver/munito"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("MUNITO_API_KEY")
	demo.ExitOnError(run.Check(munito.Config{APIKey: env.Get("MUNITO_API_KEY"), Endpoint: env.Get("MUNITO_ENDPOINT")}.Provider()))
}
