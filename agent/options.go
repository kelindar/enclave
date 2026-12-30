package agent

import (
	"context"
	"time"

	acp "github.com/coder/acp-go-sdk"
	runner "github.com/kelindar/enclave/internal/agent"
	driver "github.com/kelindar/enclave/internal/driver"
)

// Option configures Create or Open. Keep supplied values immutable during use.
type Option func(*options)

type options struct {
	cmd     driver.Command
	generic bool
	client  runner.Config
	req     runner.Request
}

// WithDir sets the worker's working directory (default /tmp).
func WithDir(dir string) Option { return func(o *options) { o.cmd.Dir = dir } }

// WithWorker sets the Eino worker command and arguments.
func WithWorker(argv ...string) Option {
	return func(o *options) { o.cmd.Argv, o.generic = argv, false }
}

// WithACP runs a generic ACP worker without Eino extensions.
func WithACP(argv ...string) Option {
	return func(o *options) { o.cmd.Argv, o.generic = argv, true }
}

// WithModel selects a model on the worker's configured endpoint or WithModelURL.
func WithModel(name string) Option {
	return func(o *options) { o.req.Model.Name = name }
}

// WithModelURL selects an OpenAI-compatible endpoint for WithModel.
func WithModelURL(url string) Option {
	return func(o *options) { o.req.Model.BaseURL = url }
}

// WithModelAuth binds a credential to an explicit model URL.
func WithModelAuth(auth Credential) Option {
	return func(o *options) { o.req.Model.Auth = auth.binding() }
}

// WithInstructions sets the worker's system instructions.
func WithInstructions(text string) Option {
	return func(o *options) { o.req.Settings.Instructions = text }
}

// WithLocalTools enables the listed tools in the sandbox. None are enabled by default.
func WithLocalTools(names ...string) Option {
	return func(o *options) { o.req.Settings.LocalTools = names }
}

// WithMaxSteps limits the number of agent steps per turn.
func WithMaxSteps(n int) Option {
	return func(o *options) { o.req.Settings.MaxSteps = n }
}

// WithTemperature sets the model temperature, including an explicit zero.
func WithTemperature(t float32) Option {
	return func(o *options) { o.req.Settings.Temperature = &t }
}

// WithMCP adds servers and their endpoint credentials.
func WithMCP(servers ...MCPServer) Option {
	return func(o *options) {
		for _, s := range servers {
			o.req.MCPServers = append(o.req.MCPServers, runner.MCPServer{Server: s.Server, Auth: s.Auth.binding()})
		}
	}
}

// WithOutbound replaces provider-injected credentials. Call with no arguments
// to clear the bindings. Omit the option to preserve existing bindings.
func WithOutbound(credentials ...Credential) Option {
	return func(o *options) {
		o.req.Outbound = make([]runner.EndpointCredential, len(credentials))
		for i, c := range credentials {
			c.External = true
			o.req.Outbound[i] = c.binding()
		}
	}
}

// WithPermission handles worker permission requests.
func WithPermission(fn func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)) Option {
	return func(o *options) { o.req.Permission = fn }
}

// WithIdleTimeout reuses the worker between turns. Zero disables reuse.
func WithIdleTimeout(d time.Duration) Option {
	return func(o *options) { o.client.ProcessIdleTimeout = d }
}

// WithMinimumTokenValidity sets the required remaining lifetime of each token.
func WithMinimumTokenValidity(d time.Duration) Option {
	return func(o *options) { o.client.MinimumTokenValidity = d }
}
