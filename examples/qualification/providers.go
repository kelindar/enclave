package main

import (
	"context"
	"errors"

	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/driver/upstash"
	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

func providerClient(name string, env demo.Env) (agent.Provider, agent.Provision, error) {
	var source sandbox.Source
	var provision agent.Provision
	switch name {
	case "upstash":
		key := env.Get("UPSTASH_BOX_API_KEY")
		endpoint := upstash.WithEndpoint(env.Get("UPSTASH_BOX_BASE_URL"))
		source = upstash.New(key, endpoint)
		provision = func(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
			runtime := upstash.WithRuntime("node")
			if id := env.Get("ENCLAVE_UPSTASH_SNAPSHOT_ID"); id != "" {
				runtime = upstash.WithSnapshot(id)
			}
			return sandbox.Create(ctx, upstash.New(key, endpoint, runtime, upstash.WithHeaders(headers)), opts.RequestID)
		}
	case "sprites":
		source = sprites.New(env.Get("SPRITES_TOKEN"))
	case "cloudflare":
		source = cloudflare.New(env.Get("ENCLAVE_CLOUDFLARE_URL"), env.Get("ENCLAVE_CLOUDFLARE_TOKEN"))
	case "munito":
		source = munito.New(env.Get("MUNITO_API_KEY"), munito.WithEndpoint(env.Get("MUNITO_ENDPOINT")))
	default:
		return nil, nil, errors.New("unknown sandbox provider")
	}
	binding, err := sandbox.Bind(source)
	if err != nil {
		return nil, nil, err
	}
	p := sandbox.ProviderOf(binding)
	if name == "munito" {
		creator, ok := p.(interface {
			CreateAgent(context.Context, string) (sandbox.SandboxRef, error)
		})
		if !ok {
			return nil, nil, sandbox.ErrUnsupported
		}
		provision = func(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
			if len(headers) > 0 {
				return sandbox.SandboxRef{}, sandbox.ErrUnsupported
			}
			return creator.CreateAgent(ctx, opts.RequestID)
		}
	}
	return p, provision, nil
}
