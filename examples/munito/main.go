package main

import (
	"github.com/kelindar/enclave/driver/munito"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("MUNITO_API_KEY")
	demo.ExitOnError(run.Check(munito.New(env.Get("MUNITO_API_KEY"), munito.WithEndpoint(env.Get("MUNITO_ENDPOINT")))))
}
