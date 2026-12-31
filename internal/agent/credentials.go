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
	return m != (ModelConfig{})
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
			return sandbox.Unsupported("configure MCP authentication")
		}
		if err := validateCredential(item.Auth, mcpEndpoint(item.Server)); err != nil {
			return err
		}
	}
	for _, auth := range req.Outbound {
		if auth.Delivery != External {
			return sandbox.Unsupported("configure outbound credentials")
		}
		if err := validateCredential(auth, auth.URL); err != nil {
			return err
		}
	}
	return nil
}

func mcpEndpoint(server acp.McpServer) string {
	switch {
	case server.Http != nil:
		return server.Http.Url
	case server.Sse != nil:
		return server.Sse.Url
	}
	return ""
}

func validateCredential(auth EndpointCredential, endpoint string) error {
	switch {
	case strings.EqualFold(auth.Header, einowire.TurnHeader):
		return sandbox.Invalid("reserved turn header")
	case auth.URL != "" && auth.URL != endpoint:
		return sandbox.Invalid("validate credential endpoint")
	case auth == (EndpointCredential{}):
		return nil
	case auth.Source == nil:
		return sandbox.Invalid("configure endpoint credential source")
	case auth.Delivery != Internal && auth.Delivery != External:
		return sandbox.Invalid("select credential delivery")
	}
	if err := validateEndpoint(endpoint, auth.Delivery); err != nil {
		return err
	}
	for _, char := range auth.Header {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$%&'*+-.^_`|~", char) {
			return sandbox.Invalid("validate credential header")
		}
	}
	return nil
}

func validateEndpoint(endpoint string, delivery Delivery) error {
	parsed, err := url.Parse(endpoint)
	switch {
	case err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "":
		return sandbox.Invalid("validate credential endpoint")
	case delivery == External && parsed.Port() != "" && parsed.Port() != "443":
		return sandbox.Unsupported("configure external HTTPS port")
	}
	return nil
}

func (out *resolvedCredentials) resolveFor(ctx context.Context, req Request, minimum time.Duration, delivery Delivery) error {
	if delivery == External && req.Outbound != nil {
		out.headers = make(map[string]map[string]string)
	}
	resolve := func(auth EndpointCredential, endpoint string) (Token, error) {
		if auth.Delivery != delivery {
			return Token{}, nil
		}
		return out.resolve(ctx, auth, endpoint, minimum)
	}
	model, err := resolve(req.Model.Auth, req.Model.BaseURL)
	if err != nil {
		return err
	}
	if delivery == Internal {
		out.model = model
	}
	for _, item := range req.MCPServers {
		token, err := resolve(item.Auth, mcpEndpoint(item.Server))
		if err != nil {
			return err
		}
		if delivery == Internal {
			out.mcp = append(out.mcp, item.withToken(token))
		}
	}
	if delivery == Internal {
		return nil
	}
	for _, auth := range req.Outbound {
		if _, err := resolve(auth, auth.URL); err != nil {
			return err
		}
	}
	return nil
}

// Replace the configured header on a copy, leaving the caller's server intact.
func (item MCPServer) withToken(token Token) acp.McpServer {
	server := item.Server
	if token.Value == "" {
		return server
	}
	name, value := httpwire.CredentialHeader(item.Auth.Header, token.Value)
	if server.Http != nil {
		http := *server.Http
		http.Headers = withHeader(http.Headers, name, value)
		server.Http = &http
	} else {
		sse := *server.Sse
		sse.Headers = withHeader(sse.Headers, name, value)
		server.Sse = &sse
	}
	return server
}

// A zero deadline means the binding has no expiry.
func (out *resolvedCredentials) limitExpiry(deadline time.Time) {
	if !deadline.IsZero() && (out.expiresAt.IsZero() || deadline.Before(out.expiresAt)) {
		out.expiresAt = deadline
	}
}

func (out resolvedCredentials) expired(minimum time.Duration) bool {
	return !out.expiresAt.IsZero() && !out.expiresAt.After(time.Now().Add(minimum))
}

func (out resolvedCredentials) checkValidity(minimum time.Duration) error {
	switch {
	case !out.bindingExpiry.IsZero() && !out.bindingExpiry.After(time.Now().Add(minimum)):
		return failure("expired external binding", ErrRecreationRequired, sandbox.NotDispatched, sandbox.ErrAuth)
	case out.expired(minimum):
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
			return sandbox.Invalid("validate HTTP MCP server")
		}
	}
	if server.Sse != nil {
		count++
		headers = server.Sse.Headers
		if server.Sse.Name == "" || server.Sse.Url == "" {
			return sandbox.Invalid("validate SSE MCP server")
		}
	}
	if server.Stdio != nil {
		count++
		if server.Stdio.Name == "" || server.Stdio.Command == "" {
			return sandbox.Invalid("validate stdio MCP server")
		}
	}
	if server.Acp != nil {
		return sandbox.Unsupported("configure ACP MCP transport")
	}
	if err := validateHeaders(headers); err != nil {
		return err
	}
	if count != 1 {
		return sandbox.Invalid("validate MCP server")
	}
	return nil
}

func validateHeaders(headers []acp.HttpHeader) error {
	for _, h := range headers {
		if strings.EqualFold(h.Name, einowire.TurnHeader) {
			return sandbox.Invalid("reserved turn header")
		}
	}
	return nil
}

func (auth EndpointCredential) token(ctx context.Context, minimum time.Duration) (Token, error) {
	var zero Token
	token, err := auth.Source.Token(ctx)
	if err != nil {
		return zero, failure("resolve endpoint credential", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	if !token.ExpiresAt.After(time.Now().Add(minimum)) && ctx.Err() == nil {
		// A source that caches a token can issue a replacement when called
		// again. Bound this attempt; invalid credentials must fail before dispatch.
		token, err = auth.Source.Token(ctx)
		if err != nil {
			return zero, failure("renew endpoint credential", sandbox.ErrAuth, sandbox.NotDispatched, nil)
		}
	}
	if token.Value == "" || strings.ContainsAny(token.Value, "\r\n\x00") || !token.ExpiresAt.After(time.Now().Add(minimum)) {
		return zero, failure("validate endpoint credential expiration", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	return token, nil
}

func (out *resolvedCredentials) resolve(ctx context.Context, auth EndpointCredential, endpointURL string, minimum time.Duration) (Token, error) {
	token, err := auth.token(ctx, minimum)
	if err != nil {
		return Token{}, err
	}
	out.secrets = append(out.secrets, token.Value)
	out.limitExpiry(token.ExpiresAt)
	if auth.Delivery == Internal {
		return token, nil
	}
	endpoint, err := url.Parse(endpointURL)
	if err != nil {
		return Token{}, sandbox.Invalid("validate credential endpoint")
	}
	name, value := httpwire.CredentialHeader(auth.Header, token.Value)
	host := strings.ToLower(endpoint.Hostname())
	if out.headers == nil {
		out.headers = make(map[string]map[string]string)
	}
	if out.headers[host] == nil {
		out.headers[host] = make(map[string]string)
	}
	if old, exists := out.headers[host][name]; exists && old != value {
		return Token{}, failure("configure conflicting outbound header", sandbox.ErrConflict, sandbox.NotDispatched, nil)
	}
	out.headers[host][name] = value
	return token, nil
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

func validateTransports(servers []acp.McpServer, caps acp.McpCapabilities) error {
	for _, server := range servers {
		if server.Http != nil && !caps.Http || server.Sse != nil && !caps.Sse || server.Acp != nil && !caps.Acp {
			return sandbox.Unsupported("negotiate MCP transport")
		}
	}
	return nil
}

func validateContent(input []acp.ContentBlock, caps acp.PromptCapabilities) error {
	for _, part := range input {
		if part.Image != nil && !caps.Image || part.Audio != nil && !caps.Audio || part.Resource != nil && !caps.EmbeddedContext {
			return sandbox.Unsupported("negotiate prompt content")
		}
	}
	return nil
}
