package cloudflare

import (
	"bytes"
	"io"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackgroundCommand(t *testing.T) {
	ctx := t.Context()
	cmd := sandbox.Command{Argv: []string{"sleep", "1"}}
	const body = `{"argv":["sleep","1"]}`
	c := controlFixture(t, "commands", body, `{"id":"job"}`)
	job, err := c.StartCommand(ctx, demoRef, cmd)
	require.NoError(t, err)
	assert.Equal(t, sandbox.CommandRef{Sandbox: demoRef, ID: "job"}, job)

	caps := conformance.Exchange{Request: capabilitiesReply.Request, Response: `{"version":1,"operations":["command_status","command_output","command_cancel"]}`}
	c = bridgeFixture(t, caps, conformance.Exchange{Request: "GET /v1/sandboxes/demo/commands/job", Response: `{"state":"exited","exit_code":7}`},
		caps, conformance.Exchange{Request: "GET /v1/sandboxes/demo/commands/job/output?offset=7&stream=stdout", Response: "out"},
		caps, conformance.Exchange{Request: "GET /v1/sandboxes/demo/commands/job/output?offset=0&stream=stderr", Response: "err"},
		caps, conformance.Exchange{Request: "POST /v1/sandboxes/demo/commands/job/cancel", JSON: "{}"})
	status, err := c.CommandStatus(ctx, job)
	require.NoError(t, err)
	assert.Equal(t, CommandStatus{State: "exited", ExitCode: new(7)}, status)
	var streams bytes.Buffer
	require.NoError(t, c.ReadCommandOutput(ctx, job, standardOutput, 7, &streams))
	require.NoError(t, c.ReadCommandOutput(ctx, job, "stderr", 0, &streams))
	assert.Equal(t, "outerr", streams.String())
	assert.NoError(t, c.CancelCommand(ctx, job))

	_, err = c.StartCommand(ctx, demoRef, sandbox.Command{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.ErrorIs(t, c.ReadCommandOutput(ctx, job, "unknown", 0, io.Discard), sandbox.ErrInvalid)
	assert.ErrorIs(t, c.ReadCommandOutput(ctx, job, standardOutput, 0, nil), sandbox.ErrInvalid)
	assert.ErrorIs(t, c.ReadCommandOutput(ctx, job, standardOutput, -1, io.Discard), sandbox.ErrInvalid)
	c = controlFixture(t, "commands", body, `{"id":".."}`)
	_, err = c.StartCommand(ctx, demoRef, cmd)
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
}
