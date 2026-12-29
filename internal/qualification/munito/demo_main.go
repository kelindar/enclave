package main

import (
	"crypto/rand"
	"github.com/kelindar/enclave/internal/qualification/internal/demo"
)

func main() {
	env := demo.MustLoadEnv("MUNITO_API_KEY")
	client := demo.ValueOrExit(demo.Munito(env))
	demo.ExitOnError(demo.Run(client, rand.Text(), nil))
}
