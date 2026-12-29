package main

import (
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
	"github.com/kelindar/enclave/sprites"
)

func main() {
	env := demo.MustLoadEnv("SPRITES_TOKEN")
	demo.ExitOnError(run.Check(sprites.New(env.Get("SPRITES_TOKEN"))))
}
