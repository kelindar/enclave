package main

import (
	"net/http"

	"github.com/kelindar/enclave/internal/cloudflare"
	env "github.com/kelindar/enclave/internal/demoenv"
	"github.com/kelindar/enclave/internal/munito"
	"github.com/kelindar/enclave/internal/sprites"
	"github.com/kelindar/enclave/internal/upstash"
)

func newCloudflare(env env.Env) (*cloudflare.Client, error) {
	token := env.Get("ENCLAVE_CLOUDFLARE_TOKEN")
	return cloudflare.New(cloudflare.Config{Endpoint: env.Get("ENCLAVE_CLOUDFLARE_URL"), Authenticate: func(req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}})
}

func newUpstash(env env.Env) (*upstash.Client, error) {
	return upstash.New(upstash.Config{APIKey: env.Get("UPSTASH_BOX_API_KEY"), BaseURL: env.Get("UPSTASH_BOX_BASE_URL")})
}

func newMunito(env env.Env) (*munito.Client, error) {
	return munito.New(munito.Config{APIKey: env.Get("MUNITO_API_KEY"), Endpoint: env.Get("MUNITO_ENDPOINT")})
}

func newSprites(env env.Env) (*sprites.Client, error) {
	return sprites.New(sprites.Config{Token: env.Get("SPRITES_TOKEN")})
}
