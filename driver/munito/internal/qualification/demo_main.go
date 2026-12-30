package main

import (
	"crypto/rand"
	"github.com/kelindar/enclave/driver/munito/internal/munito"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

func main() {
	env := demo.MustLoadEnv("MUNITO_API_KEY")
	client := demo.ValueOrExit(newClient(env))
	demo.ExitOnError(demo.Run(client, rand.Text(), nil))
}

func newClient(env demo.Env) (*munito.Client, error) {
	return munito.New(munito.Config{APIKey: env.Get("MUNITO_API_KEY"), Endpoint: env.Get("MUNITO_ENDPOINT")})
}
