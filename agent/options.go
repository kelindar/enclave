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

func (o *options) configureLaunch() error {
	m := &o.req.Model
	switch {
	case o.generic:
	case m.Name != "" && m.BaseURL == "" && m.Auth == (runner.EndpointCredential{}):
		// A name alone selects a model on the worker's existing endpoint.
		o.cmd.Env = map[string]string{"ENCLAVE_MODEL_NAME": m.Name}
		m.Name = ""
	case runner.ValidateEino(*m) != nil:
		return driver.Invalid("configure model name and endpoint")
	}
	if err := driver.ValidateCommand(o.cmd); err != nil {
		return err
	}
	launch, err := runner.WorkerLaunch(o.cmd, o.req, o.generic)
	if err != nil {
		return err
	}
	o.client.Cwd, o.client.Launch = o.cmd.Dir, launch
	return nil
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

// WithModel selects a model on the worker's configured endpoint or Settings.ModelURL.
func WithModel(name string) Option {
	return func(o *options) { o.req.Model.Name = name }
}

// Settings groups optional model, turn and worker controls.
type Settings struct {
	ModelURL             string     // OpenAI-compatible endpoint for WithModel.
	ModelAuth            Credential // Requires an explicit ModelURL.
	Temperature          *float32   // nil uses the model default. Use new(float32(0)) for zero.
	MaxSteps             int
	Permission           func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	IdleTimeout          time.Duration // Zero starts a fresh worker per turn.
	MinimumTokenValidity time.Duration
}

// WithSettings replaces all advanced settings, leaving other options intact.
func WithSettings(s Settings) Option {
	return func(o *options) {
		o.req.Model.BaseURL, o.req.Model.Auth = s.ModelURL, s.ModelAuth.binding()
		o.req.Settings.Temperature, o.req.Settings.MaxSteps = s.Temperature, s.MaxSteps
		o.req.Permission = s.Permission
		o.client.ProcessIdleTimeout, o.client.MinimumTokenValidity = s.IdleTimeout, s.MinimumTokenValidity
	}
}

// WithInstructions sets the worker's system instructions.
func WithInstructions(text string) Option {
	return func(o *options) { o.req.Settings.Instructions = text }
}

// WithLocalTools enables the listed tools in the sandbox. None are enabled by default.
func WithLocalTools(names ...string) Option {
	return func(o *options) { o.req.Settings.LocalTools = names }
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
