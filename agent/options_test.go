package agent

import (
	"context"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave"
	runner "github.com/kelindar/enclave/internal/agent"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestOptions(t *testing.T) {
	auth := Credential{URL: "https://example.org", Token: func(context.Context) (string, time.Time, error) { return "token", time.Now().Add(time.Hour), nil }}
	var o options
	for _, apply := range []Option{
		WithWorker("worker", "--flag"), WithDir("/app"),
		WithModel("m"),
		WithInstructions("test"), WithLocalTools("shell"),
		WithMCP(MCPServer{Auth: auth}),
		WithSettings(Settings{
			ModelURL: "https://example.org", ModelAuth: auth, Temperature: new(float32(0)), MaxSteps: 7,
			IdleTimeout: time.Minute, MinimumTokenValidity: time.Second,
			Permission: func(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
				return acp.RequestPermissionResponse{}, nil
			},
		}),
	} {
		apply(&o)
	}
	require.Equal(t, []string{"worker", "--flag"}, o.cmd.Argv)
	require.Equal(t, "/app", o.cmd.Dir)
	require.Equal(t, "m", o.req.Model.Name)
	require.Equal(t, "https://example.org", o.req.Model.BaseURL)
	require.Equal(t, runner.Internal, o.req.Model.Auth.Delivery)
	require.Equal(t, runner.Internal, o.req.MCPServers[0].Auth.Delivery)
	require.NotNil(t, o.req.Permission)
	require.Equal(t, float32(0), *o.req.Settings.Temperature)
	require.Equal(t, 7, o.req.Settings.MaxSteps)
	require.Equal(t, "test", o.req.Settings.Instructions)
	require.Equal(t, []string{"shell"}, o.req.Settings.LocalTools)
	require.Equal(t, time.Minute, o.client.ProcessIdleTimeout)
	require.Equal(t, time.Second, o.client.MinimumTokenValidity)
	WithSettings(Settings{MaxSteps: 2})(&o)
	require.Equal(t, 2, o.req.Settings.MaxSteps)
	require.Nil(t, o.req.Settings.Temperature)
	require.Nil(t, o.req.Permission)
	require.Zero(t, o.client.ProcessIdleTimeout)
	require.Equal(t, runner.ModelConfig{Name: "m"}, o.req.Model)
	require.Equal(t, "test", o.req.Settings.Instructions)
	require.Nil(t, o.req.Outbound)
	WithOutbound(auth)(&o)
	require.Equal(t, runner.External, o.req.Outbound[0].Delivery)
	WithOutbound()(&o)
	require.NotNil(t, o.req.Outbound)
	require.Empty(t, o.req.Outbound)
}

type commandProbe struct {
	driver.Driver
	command driver.Command
}

func (*commandProbe) Status(context.Context, enclave.Ref) (enclave.Status, error) {
	return enclave.Status{State: "running"}, nil
}
func (p *commandProbe) Create(context.Context, driver.CreateOptions) (enclave.Ref, error) {
	return enclave.Ref{Provider: "fixture", ID: "test"}, nil
}
func (p *commandProbe) OpenProcess(_ context.Context, _ enclave.Ref, cmd driver.Command) (driver.Process, error) {
	p.command = cmd
	return nil, driver.ErrUnsupported
}

func TestModelDefaults(t *testing.T) {
	p := new(commandProbe)
	box, err := enclave.Create(t.Context(), driver.Configure(p, nil, nil), enclave.WithName("test"))
	require.NoError(t, err)
	s, err := Create(box, WithModel("fixture"), WithInstructions("test"))
	require.NoError(t, err)
	defer s.Close()
	_, err = s.Run(t.Context(), "hi")
	require.Error(t, err)
	require.Equal(t, []string{"enclave-eino"}, p.command.Argv)
	require.Equal(t, "/tmp", p.command.Dir)
	require.Equal(t, map[string]string{"ENCLAVE_MODEL_NAME": "fixture"}, p.command.Env)
	_, err = Create(box, WithACP("agent"), WithModel("fixture"))
	require.ErrorIs(t, err, driver.ErrUnsupported)
	_, err = Create(box, WithModel("m"), WithSettings(Settings{ModelAuth: Credential{Token: func(context.Context) (string, time.Time, error) {
		t.Fatal("must not resolve credentials without an endpoint")
		return "", time.Time{}, nil
	}}}))
	require.ErrorIs(t, err, driver.ErrInvalid)
	_, err = Create(box, nil)
	require.ErrorIs(t, err, driver.ErrInvalid)
}
