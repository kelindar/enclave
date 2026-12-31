// Command qualification runs agent turns against a configured sandbox provider.
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/kelindar/enclave/internal/agent"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

type fixedSource struct{ token agent.Token }

func (s fixedSource) Token(context.Context) (agent.Token, error) { return s.token, nil }

func endpointCredential(env demo.Env, prefix string) (agent.EndpointCredential, error) {
	value := env.Get(prefix + "_TOKEN")
	if value == "" {
		return agent.EndpointCredential{}, nil
	}
	expires, err := time.Parse(time.RFC3339, env.Get(prefix+"_EXPIRES_AT"))
	if err != nil {
		return agent.EndpointCredential{}, fmt.Errorf("set %s_EXPIRES_AT to an RFC3339 timestamp", prefix)
	}
	return agent.EndpointCredential{Delivery: agent.Internal, Source: fixedSource{agent.Token{Value: value, ExpiresAt: expires}}}, nil
}
