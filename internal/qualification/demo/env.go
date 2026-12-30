package demo

import env "github.com/kelindar/enclave/internal/demoenv"

type Env = env.Env

var LoadEnv = env.LoadEnv
var MustLoadEnv = env.MustLoadEnv
var Name = env.Name
var ExitOnError = env.ExitOnError

func ValueOrExit[T any](value T, err error) T { return env.ValueOrExit(value, err) }
