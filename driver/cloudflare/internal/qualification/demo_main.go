package main

import (
	"github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"net/http"
)

func main() {
	env := demo.MustLoadEnv("ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
	client := demo.ValueOrExit(newClient(env))
	demo.ExitOnError(demo.Run(client, demo.Name(), nil))
}

func newClient(env demo.Env) (*cloudflare.Client, error) {
	token := env.Get("ENCLAVE_CLOUDFLARE_TOKEN")
	return cloudflare.New(cloudflare.Config{Endpoint: env.Get("ENCLAVE_CLOUDFLARE_URL"), Authenticate: func(req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}})
}
