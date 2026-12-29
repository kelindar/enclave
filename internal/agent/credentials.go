package agent

import (
	"context"
	"net/url"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/httpwire"
)

type CredentialSource interface {
	Token(context.Context) (Token, error)
}

type Token struct {
	Value     string
	ExpiresAt time.Time
}

type Delivery string

const (
	Internal Delivery = "internal"
	External Delivery = "external"
)

// EndpointCredential specifies an expirable credential for an HTTPS endpoint.
// Authorization uses Bearer by default. Other headers use the raw token.
type EndpointCredential struct {
	// URL is required for Outbound credentials. Model and MCP credentials
	// derive their endpoint from the model or server configuration.
	URL      string
	Header   string
	Delivery Delivery
	Source   CredentialSource
}

type ModelConfig struct {
	Name    string
	BaseURL string
	Auth    EndpointCredential
}

func (m ModelConfig) configured() bool {
	return m.Name != "" || m.BaseURL != "" || m.Auth.Source != nil || m.Auth.Delivery != "" || m.Auth.Header != "" || m.Auth.URL != ""
}

type MCPServer struct {
	Server acp.McpServer
	Auth   EndpointCredential
}

type resolvedCredentials struct {
	mcp           []acp.McpServer
	model         Token
	headers       map[string]map[string]string
	secrets       []string
	expiresAt     time.Time
	bindingExpiry time.Time
}

func validateCredentials(req Request) error {
	if err := validateCredential(req.Model.Auth, req.Model.BaseURL); err != nil {
		return err
	}
	for _, item := range req.MCPServers {
		if err := validateMCP(item.Server); err != nil {
			return err
		}
		if item.Server.Stdio != nil && item.Auth.Source != nil {
			return failure("configure MCP authentication", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
		if err := validateCredential(item.Auth, mcpEndpoint(item.Server)); err != nil {
			return err
		}
	}
	for _, auth := range req.Outbound {
		if auth.Delivery != External {
			return failure("configure outbound credentials", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
		if err := validateCredential(auth, auth.URL); err != nil {
			return err
		}
	}
	return nil
}

func mcpEndpoint(server acp.McpServer) string {
	if server.Http != nil {
		return server.Http.Url
	}
	if server.Sse != nil {
		return server.Sse.Url
	}
	return ""
}

func validateCredential(auth EndpointCredential, endpoint string) error {
	if strings.EqualFold(auth.Header, einowire.TurnHeader) {
		return failure("reserved turn header", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	if auth.URL != "" && auth.URL != endpoint {
		return failure("validate credential endpoint", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	if auth.Source == nil {
		if auth.Delivery != "" || auth.Header != "" || auth.URL != "" {
			return failure("configure endpoint credential source", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
		return nil
	}
	if auth.Delivery != Internal && auth.Delivery != External {
		return failure("select credential delivery", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	parsed, err := credentialEndpoint(endpoint)
	if err != nil {
		return err
	}
	if auth.Delivery == External && parsed.Port() != "" && parsed.Port() != "443" {
		return failure("configure external HTTPS port", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
	}
	for _, char := range auth.Header {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$%&'*+-.^_`|~", char) {
			return failure("validate credential header", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	return nil
}

func (out *resolvedCredentials) resolveFor(ctx context.Context, req Request, minimum time.Duration, delivery Delivery) error {
	if delivery == External && req.Outbound != nil {
		out.headers = make(map[string]map[string]string)
	}
	resolve := func(auth EndpointCredential, endpoint string) (Token, string, string, error) {
		if auth.Delivery != delivery {
			return Token{}, "", "", nil
		}
		return out.resolve(ctx, auth, endpoint, minimum)
	}
	model, _, _, err := resolve(req.Model.Auth, req.Model.BaseURL)
	if err != nil {
		return err
	}
	if delivery == Internal {
		out.model = model
	}
	for _, item := range req.MCPServers {
		server := item.Server
		_, name, value, err := resolve(item.Auth, mcpEndpoint(server))
		if err != nil {
			return err
		}
		if delivery != Internal {
			continue
		}
		if name != "" {
			if server.Http != nil {
				copy := *server.Http
				copy.Headers = withHeader(copy.Headers, name, value)
				server.Http = &copy
			} else {
				copy := *server.Sse
				copy.Headers = withHeader(copy.Headers, name, value)
				server.Sse = &copy
			}
		}
		out.mcp = append(out.mcp, server)
	}
	if delivery == External {
		for _, auth := range req.Outbound {
			if _, _, _, err := resolve(auth, auth.URL); err != nil {
				return err
			}
		}
	}
	return nil
}

func (out resolvedCredentials) expired(minimum time.Duration) bool {
	return !out.expiresAt.IsZero() && !out.expiresAt.After(time.Now().Add(minimum))
}

func (out resolvedCredentials) checkValidity(minimum time.Duration) error {
	if !out.bindingExpiry.IsZero() && !out.bindingExpiry.After(time.Now().Add(minimum)) {
		return failure("expired external binding", ErrRecreationRequired, sandbox.NotDispatched, sandbox.ErrAuth)
	}
	if out.expired(minimum) {
		return failure("validate endpoint credential expiration", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	return nil
}

func validateMCP(server acp.McpServer) error {
	count := 0
	var headers []acp.HttpHeader
	if server.Http != nil {
		count++
		headers = server.Http.Headers
		if server.Http.Name == "" || server.Http.Url == "" {
			return failure("validate HTTP MCP server", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	if server.Sse != nil {
		count++
		headers = server.Sse.Headers
		if server.Sse.Name == "" || server.Sse.Url == "" {
			return failure("validate SSE MCP server", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	if server.Stdio != nil {
		count++
		if server.Stdio.Name == "" || server.Stdio.Command == "" {
			return failure("validate stdio MCP server", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	if server.Acp != nil {
		return failure("configure ACP MCP transport", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
	}
	for _, h := range headers {
		if strings.EqualFold(h.Name, einowire.TurnHeader) {
			return failure("reserved turn header", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
	}
	if count != 1 {
		return failure("validate MCP server", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	return nil
}

func credentialEndpoint(endpointURL string) (*url.URL, error) {
	endpoint, err := url.Parse(endpointURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return nil, failure("validate credential endpoint", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
	}
	return endpoint, nil
}

func (out *resolvedCredentials) resolve(ctx context.Context, auth EndpointCredential, endpointURL string, minimum time.Duration) (Token, string, string, error) {
	var zero Token
	token, err := auth.Source.Token(ctx)
	if err != nil {
		return zero, "", "", failure("resolve endpoint credential", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	if !token.ExpiresAt.After(time.Now().Add(minimum)) && ctx.Err() == nil {
		// A source that caches a token can issue a replacement when called
		// again. Bound this attempt; invalid credentials must fail before dispatch.
		token, err = auth.Source.Token(ctx)
		if err != nil {
			return zero, "", "", failure("renew endpoint credential", sandbox.ErrAuth, sandbox.NotDispatched, nil)
		}
	}
	if token.Value == "" || strings.ContainsAny(token.Value, "\r\n\x00") || !token.ExpiresAt.After(time.Now().Add(minimum)) {
		return zero, "", "", failure("validate endpoint credential expiration", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	name, value := httpwire.CredentialHeader(auth.Header, token.Value)
	out.secrets = append(out.secrets, token.Value)
	if out.expiresAt.IsZero() || token.ExpiresAt.Before(out.expiresAt) {
		out.expiresAt = token.ExpiresAt
	}
	if auth.Delivery == External {
		endpoint, _ := url.Parse(endpointURL) // validated before credential resolution
		host := strings.ToLower(endpoint.Hostname())
		if out.headers == nil {
			out.headers = make(map[string]map[string]string)
		}
		if out.headers[host] == nil {
			out.headers[host] = make(map[string]string)
		}
		if old, exists := out.headers[host][name]; exists && old != value {
			return zero, "", "", failure("configure conflicting outbound header", sandbox.ErrConflict, sandbox.NotDispatched, nil)
		}
		out.headers[host][name] = value
	}
	return token, name, value, nil
}

func withHeader(headers []acp.HttpHeader, name, value string) []acp.HttpHeader {
	out := make([]acp.HttpHeader, 0, len(headers)+1)
	for _, header := range headers {
		if !strings.EqualFold(header.Name, name) {
			out = append(out, header)
		}
	}
	return append(out, acp.HttpHeader{Name: name, Value: value})
}

func validateCapabilities(input []acp.ContentBlock, mcp []acp.McpServer, caps acp.AgentCapabilities) error {
	for _, server := range mcp {
		if server.Http != nil && !caps.McpCapabilities.Http || server.Sse != nil && !caps.McpCapabilities.Sse || server.Acp != nil && !caps.McpCapabilities.Acp {
			return failure("negotiate MCP transport", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
	}
	for _, part := range input {
		if part.Image != nil && !caps.PromptCapabilities.Image || part.Audio != nil && !caps.PromptCapabilities.Audio || part.Resource != nil && !caps.PromptCapabilities.EmbeddedContext {
			return failure("negotiate prompt content", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
	}
	return nil
}
