package main

import (
	"github.com/kelindar/enclave/driver/sprites"
	run "github.com/kelindar/enclave/examples/internal/demo"
	"github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	env := demo.MustLoadEnv("SPRITES_TOKEN")
	demo.ExitOnError(run.Check(sprites.New(env.Get("SPRITES_TOKEN"))))
}
