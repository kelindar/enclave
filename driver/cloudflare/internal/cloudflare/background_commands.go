package cloudflare

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

var _ sandbox.CommandStarter = (*Client)(nil)

type CommandStatus struct {
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code"`
}

func (c *Client) StartCommand(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.CommandRef, error) {
	var record struct {
		ID string `json:"id"`
	}
	target := route{Path: "commands", Err: sandbox.ValidateCommand(cmd)}
	if err := c.control(ctx, ref, target, cmd, &record); err != nil {
		return sandbox.CommandRef{}, err
	}
	if !httpwire.ValidSegment(record.ID) {
		return sandbox.CommandRef{}, &sandbox.Error{Op: "read Cloudflare command reference", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return sandbox.CommandRef{Sandbox: ref, ID: record.ID}, nil
}
func (c *Client) CommandStatus(ctx context.Context, ref sandbox.CommandRef) (CommandStatus, error) {
	var status CommandStatus
	target := c.commandRoute(ctx, ref, "commands", "command_status", "validate Cloudflare command reference")
	err := c.json(ctx, http.MethodGet, target, nil, &status)
	return status, err
}
func (c *Client) ReadCommandOutput(ctx context.Context, ref sandbox.CommandRef, stream string, offset int64, dst io.Writer) error {
	if (stream != "stdout" && stream != "stderr") || dst == nil || offset < 0 {
		return httpwire.Invalid("read Cloudflare command output")
	}
	target := c.commandRoute(ctx, ref, "commands", "command_output", "validate Cloudflare command reference")
	query := url.Values{"stream": {stream}, "offset": {strconv.FormatInt(offset, 10)}}
	return c.read(ctx, target.Append("/output").WithQuery(query), dst)
}
func (c *Client) CancelCommand(ctx context.Context, ref sandbox.CommandRef) error {
	target := c.commandRoute(ctx, ref, "commands", "command_cancel", "validate Cloudflare command reference")
	return c.json(ctx, http.MethodPost, target.Append("/cancel"), struct{}{}, nil)
}

func (c *Client) commandRoute(ctx context.Context, ref sandbox.CommandRef, collection, capability, invalidOp string) route {
	target := sandboxRoute(ref.Sandbox).RejectIf(!httpwire.ValidSegment(ref.ID), invalidOp, "").
		Append("/" + collection + "/" + url.PathEscape(ref.ID))
	return c.requireRoute(ctx, target, capability)
}
