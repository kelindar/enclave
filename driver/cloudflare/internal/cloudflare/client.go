// Package cloudflare connects to a caller-operated Cloudflare sandbox bridge.
package cloudflare

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

const provider = "cloudflare"

type Config struct {
	Endpoint        string
	HTTPClient      *http.Client
	Authenticate    func(*http.Request) error
	WebSocketDialer *websocket.Dialer
}
type Client struct {
	endpoint string
	http     http.Client
	auth     func(*http.Request) error
	ws       websocket.Dialer
}

var _ sandbox.Provider = (*Client)(nil)
var _ sandbox.Streamer = (*Client)(nil)

func New(config Config) (*Client, error) {
	endpoint, err := httpwire.Endpoint(config.Endpoint, "configure Cloudflare bridge")
	if err != nil {
		return nil, err
	}
	return &Client{
		endpoint: endpoint,
		http:     httpwire.Client(config.HTTPClient, 0),
		auth:     config.Authenticate,
		ws:       *cmp.Or(config.WebSocketDialer, websocket.DefaultDialer),
	}, nil
}

type Capabilities struct {
	Version    int      `json:"version"`
	Operations []string `json:"operations"`
}

func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	var caps Capabilities
	err := c.json(ctx, http.MethodGet, route{Path: "/capabilities"}, nil, &caps)
	if err == nil && caps.Version != 1 {
		err = &sandbox.Error{Op: "negotiate Cloudflare bridge version", Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return caps, err
}
func (c *Client) Create(ctx context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	return c.CreateWithHeaders(ctx, opts, nil)
}
func (c *Client) UpdateHeaders(ctx context.Context, ref sandbox.SandboxRef, headers map[string]map[string]string) error {
	target := c.requireRoute(ctx, sandboxRoute(ref).Append("/headers"), "outbound_headers")
	return c.json(ctx, http.MethodPut, target, struct {
		Headers map[string]map[string]string `json:"headers"`
	}{headers}, nil)
}

// CreateWithHeaders creates the sandbox with an optional outbound header policy.
func (c *Client) CreateWithHeaders(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
	return c.create(ctx, opts, headers, 0)
}

// CreateWithIdleTimeout applies the timeout after creation when the bridge supports it.
func (c *Client) CreateWithIdleTimeout(ctx context.Context, opts sandbox.CreateOptions, timeout time.Duration) (sandbox.SandboxRef, error) {
	return c.create(ctx, opts, nil, timeout)
}

func (c *Client) create(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string, timeout time.Duration) (sandbox.SandboxRef, error) {
	ref := sandbox.SandboxRef{Provider: provider, ID: opts.RequestID}
	target := sandboxRoute(ref).RejectIf(timeout != 0 && !validTimeout(timeout), "set Cloudflare inactivity timeout", "")
	if target.Err != nil {
		return sandbox.SandboxRef{}, target.Err
	}
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	if len(headers) != 0 && !slices.Contains(caps.Operations, "outbound_headers") {
		return sandbox.SandboxRef{}, sandbox.Unsupported("outbound_headers")
	}
	err = c.json(ctx, http.MethodPut, target, struct {
		Headers map[string]map[string]string `json:"headers,omitempty"`
	}{headers}, nil)
	if err != nil && !errors.Is(err, sandbox.ErrUnknown) {
		return sandbox.SandboxRef{}, err
	}
	if err != nil || timeout == 0 {
		return ref, err
	}
	if !slices.Contains(caps.Operations, "inactivity") {
		slog.WarnContext(ctx, "sandbox idle timeout unsupported, keeping provider defaults", "provider", provider, "timeout", timeout)
		return ref, nil
	}
	return ref, c.setInactivity(ctx, target.Append("/inactivity"), timeout)
}

type route = httpwire.Route

func sandboxRoute(ref sandbox.SandboxRef) route {
	return sandboxRouteAfter(ref, nil)
}
func sandboxRouteAfter(ref sandbox.SandboxRef, err error) route {
	return (route{Err: err}).Check(sandbox.ValidateRef(ref, provider)).
		RejectIf(!httpwire.ValidSegment(ref.ID), "route Cloudflare sandbox", "").
		Append("/sandboxes/" + url.PathEscape(ref.ID))
}
func (c *Client) requireRoute(ctx context.Context, target route, operation string) route {
	if target.Err != nil {
		return target
	}
	caps, err := c.Capabilities(ctx)
	if err == nil && operation != "" && !slices.Contains(caps.Operations, operation) {
		err = &sandbox.Error{Op: operation, Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return target.Check(err)
}
func (c *Client) Status(ctx context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	var status sandbox.Status
	err := c.json(ctx, http.MethodGet, sandboxRoute(ref), nil, &status)
	if err == nil {
		status.State = httpwire.NormalizeState(status.State)
	}
	return status, err
}
func (c *Client) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	target := c.requireRoute(ctx, sandboxRoute(ref), "")
	if target.Err != nil {
		return target.Err
	}
	return httpwire.IgnoreNotFound(c.json(ctx, http.MethodDelete, target, nil, nil))
}
func (c *Client) ReadFile(ctx context.Context, ref sandbox.SandboxRef, file string, dst io.Writer) error {
	return c.read(ctx, fileRoute(ref, file, dst != nil), dst)
}
func (c *Client) read(ctx context.Context, target route, dst io.Writer) error {
	resp, err := c.request(ctx, http.MethodGet, target, "", nil)
	return httpwire.CopyReply(resp, err, dst, nil)
}
func (c *Client) WriteFile(ctx context.Context, ref sandbox.SandboxRef, file string, src io.Reader) error {
	target := c.requireRoute(ctx, fileRoute(ref, file, src != nil), "")
	return httpwire.CloseResponse(c.request(ctx, http.MethodPut, target, "application/octet-stream", src))
}
func fileRoute(ref sandbox.SandboxRef, file string, hasIO bool) route {
	return sandboxRoute(ref).
		RejectIf(!hasIO || file == "" || strings.ContainsRune(file, 0), "access Cloudflare sandbox file", "").
		Append("/files").WithQuery(url.Values{"path": {file}})
}
func (c *Client) Exec(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	return execwire.Collect(ctx, c, ref, cmd)
}

type execEvent struct {
	Type   string         `json:"type"`
	Data   []byte         `json:"data"`
	Result sandbox.Result `json:"result"`
}

func (c *Client) ExecStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	target := c.requireRoute(ctx, sandboxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Append("/exec"), "")
	resp, err := c.requestJSON(ctx, http.MethodPost, target, cmd, "encode Cloudflare command")
	return execwire.ReadResponse(resp, err, 256<<10, func(e execEvent) (execwire.Frame, error) {
		e.Result.Stdout, e.Result.Stderr = nil, nil
		return execwire.Frame{Type: e.Type, Data: e.Data, Result: e.Result}, nil
	}, stdout, stderr, func(_ bool, err error) error {
		if err == io.EOF {
			err = nil
		}
		return &sandbox.Error{Op: "read Cloudflare command output", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: resp.Header.Get("X-Request-ID"), Cause: err}
	})
}
func (c *Client) json(ctx context.Context, method string, target route, input, output any) error {
	resp, err := c.requestJSON(ctx, method, target, input, "encode Cloudflare bridge request")
	failure := sandbox.Error{Op: "decode Cloudflare bridge response", Kind: sandbox.ErrTemporary, Outcome: httpwire.ResponseOutcome(method)}
	return httpwire.DecodeJSONReply(resp, err, output, failure, httpwire.JSONReplyOptions{Limit: new(int64(1 << 20))})
}
func (c *Client) requestJSON(ctx context.Context, method string, target route, input any, op string) (*http.Response, error) {
	body, err := target.EncodeJSON(input, op)
	return c.request(ctx, method, target.Check(err), "application/json", body)
}
func (c *Client) request(ctx context.Context, method string, target route, contentType string, body io.Reader) (*http.Response, error) {
	op := method + " Cloudflare bridge"
	target.Path = c.endpoint + "/v1" + target.Path
	return httpwire.Send(ctx, &c.http, method, target, body,
		httpwire.RequestHeaders{ContentType: contentType, Authenticate: c.auth},
		httpwire.ResponsePolicy{Operation: op, Rejection: func(_ *http.Request, resp *http.Response) error {
			return bridgeResponseError(resp, op, method != http.MethodGet)
		}})
}
func bridgeResponseError(resp *http.Response, op string, mutation bool) *sandbox.Error {
	failure := &sandbox.Error{Op: op, Kind: httpwire.StatusKind(resp.StatusCode, sandbox.ErrTemporary), RequestID: resp.Header.Get("X-Request-ID")}
	if mutation {
		failure.Outcome = sandbox.Unknown
	}
	var payload struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload)
	switch resp.StatusCode {
	case http.StatusUnprocessableEntity:
		failure.Kind = sandbox.ErrInvalid
	case http.StatusConflict:
		switch payload.Code {
		case "state":
			failure.Kind = sandbox.ErrState
		case "stale":
			failure.Kind = sandbox.ErrStale
		}
	case http.StatusNotImplemented:
		failure.Kind = sandbox.ErrUnsupported
	}
	if failure.Kind != sandbox.ErrTemporary {
		failure.Outcome = sandbox.Rejected
	}
	return failure
}
