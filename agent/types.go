package agent

import (
	"context"
	"time"

	acp "github.com/coder/acp-go-sdk"
	runner "github.com/kelindar/enclave/internal/agent"
)

// Ref identifies a conversation in its owning sandbox.
type Ref = runner.SessionRef

// Result includes the session, output and Eino message delta.
type Result = runner.Result

// Event carries ordered session, tool, permission and completion updates.
type Event = runner.Event

// SessionReady is the last opportunity to persist identity before dispatch.
const SessionReady = runner.SessionReady

// Model selects an OpenAI-compatible model endpoint for Eino.
type Model struct {
	Name, BaseURL string
	Auth          Credential
}

// MCPServer binds credentials to a specific MCP endpoint.
type MCPServer struct {
	Server acp.McpServer
	Auth   Credential
}

// Credential supplies an expiring token at turn time. The default header is
// Authorization with Bearer authentication. External requires provider injection.
// URL is required only for additional outbound bindings.
type Credential struct {
	URL, Header string
	External    bool
	Token       func(context.Context) (value string, expires time.Time, err error)
}

type tokenSource func(context.Context) (string, time.Time, error)

func (f tokenSource) Token(ctx context.Context) (runner.Token, error) {
	value, expires, err := f(ctx)
	return runner.Token{Value: value, ExpiresAt: expires}, err
}

func (c Credential) binding() runner.EndpointCredential {
	auth := runner.EndpointCredential{URL: c.URL, Header: c.Header}
	if c.Token != nil {
		auth.Source = tokenSource(c.Token)
		auth.Delivery = runner.Internal
	}
	if c.External {
		auth.Delivery = runner.External
	}
	return auth
}
