package sprites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
	fly "github.com/superfly/sprites-go"
)

// Service describes a native Sprites managed service and its current state.
type Service struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Dir      string            `json:"dir,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Needs    []string          `json:"needs"`
	HTTPPort *int              `json:"http_port,omitempty"`
	State    *ServiceState     `json:"state,omitempty"`
}

// ServiceWithState aliases Service for callers using the official SDK's terminology.
type ServiceWithState = Service

// ServiceSpec is the request body for creating or updating a service.
type ServiceSpec struct {
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args,omitempty"`
	Dir      string            `json:"dir,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	HTTPPort *int              `json:"http_port,omitempty"`
	Needs    []string          `json:"needs,omitempty"`
}

// ServiceRequest is an alias matching the official SDK name.
type ServiceRequest = ServiceSpec

// ServiceState is the provider's runtime state for a managed service.
type ServiceState fly.ServiceState

// ServiceResult is returned by the synchronous create/update endpoint.
type ServiceResult struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// ServiceLogEvent is one NDJSON event from a service operation or log stream.
type ServiceLogEvent fly.ServiceLogEvent

// ServiceActionOptions sets Duration for create, start, and restart or Timeout
// for stop. Zero keeps the provider default.
type ServiceActionOptions struct {
	Duration time.Duration
	Timeout  time.Duration
}

// ServiceLogStream is a streaming NDJSON response. Closing it releases the
// HTTP connection; it does not stop a remote service.
type ServiceLogStream struct {
	body      io.ReadCloser
	scanner   *bufio.Scanner
	requestID string
}

// ServiceStream is an alias matching the official SDK's name.
type ServiceStream = ServiceLogStream

// Next decodes one event and returns io.EOF when the provider closes the stream.
func (s *ServiceLogStream) Next() (*ServiceLogEvent, error) {
	if s == nil || s.scanner == nil {
		return nil, io.EOF
	}
	for s.scanner.Scan() {
		line := s.scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event ServiceLogEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, &sandbox.Error{Op: "decode Sprite service event", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: s.requestID, Cause: err}
		}
		return &event, nil
	}
	if err := s.scanner.Err(); err != nil {
		return nil, &sandbox.Error{Op: "read Sprite service stream", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: s.requestID, Cause: err}
	}
	return nil, io.EOF
}

// Close releases the stream connection. It does not send a stop request.
func (s *ServiceLogStream) Close() error {
	if s == nil || s.body == nil {
		return nil
	}
	return s.body.Close()
}

// ProcessAll consumes the stream until EOF, invoking handler for each event.
func (s *ServiceLogStream) ProcessAll(handler func(*ServiceLogEvent) error) error {
	if handler == nil {
		return httpwire.Invalid("process Sprite service stream")
	}
	defer s.Close()
	for {
		event, err := s.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := handler(event); err != nil {
			return err
		}
	}
}

// ListServices lists all managed services and their current states.
func (c *Client) ListServices(ctx context.Context, ref sandbox.SandboxRef) ([]Service, error) {
	services, err := jsonValue[[]Service](ctx, c, ref, http.MethodGet, route{Path: "/services"}, "list Sprite services", nil)
	if err != nil {
		return nil, err
	}
	return services, nil
}

// GetService returns one managed service.
func (c *Client) GetService(ctx context.Context, ref sandbox.SandboxRef, name string) (Service, error) {
	const op = "get Sprite service"
	target := serviceRoute(name, op)
	return jsonValue[Service](ctx, c, ref, http.MethodGet, target, op, nil)
}

// CreateService creates or updates a managed service. See ServiceLogs for its output.
func (c *Client) CreateService(ctx context.Context, ref sandbox.SandboxRef, name string, spec ServiceSpec) (ServiceResult, error) {
	return c.CreateServiceWithOptions(ctx, ref, name, spec, ServiceActionOptions{})
}

// CreateServiceWithOptions creates or updates a service and passes the
// provider's optional log-monitoring query parameters when supplied.
func (c *Client) CreateServiceWithOptions(ctx context.Context, ref sandbox.SandboxRef, name string, spec ServiceSpec, opts ServiceActionOptions) (ServiceResult, error) {
	const op = "create Sprite service"
	target := opts.apply(serviceRoute(name, op).Check(validateServiceSpec(spec)), op)
	return jsonValue[ServiceResult](ctx, c, ref, http.MethodPut, target, op, spec)
}

// DeleteService deletes a managed service. This endpoint is implemented by
// the official Go SDK even though it is not listed in every API index build.
func (c *Client) DeleteService(ctx context.Context, ref sandbox.SandboxRef, name string) error {
	const op = "delete Sprite service"
	target := serviceRoute(name, op)
	return c.jsonCall(ctx, ref, http.MethodDelete, target, nil, op, nil)
}

// ServiceLogs opens the service's raw NDJSON log stream.
func (c *Client) ServiceLogs(ctx context.Context, ref sandbox.SandboxRef, name string) (*ServiceLogStream, error) {
	const op = "get Sprite service logs"
	return c.serviceStream(ctx, ref, http.MethodGet, serviceRoute(name, op).Append("/logs"), op)
}

// GetServiceLogs is an alias matching the API operation name.
func (c *Client) GetServiceLogs(ctx context.Context, ref sandbox.SandboxRef, name string) (*ServiceLogStream, error) {
	return c.ServiceLogs(ctx, ref, name)
}

// StartService starts a service and returns its lifecycle/log stream.
func (c *Client) StartService(ctx context.Context, ref sandbox.SandboxRef, name string, opts ServiceActionOptions) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "start", opts)
}

// RestartService restarts a service and returns its lifecycle/log stream.
func (c *Client) RestartService(ctx context.Context, ref sandbox.SandboxRef, name string, opts ServiceActionOptions) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "restart", opts)
}

// StopService stops a service and returns its lifecycle/log stream.
func (c *Client) StopService(ctx context.Context, ref sandbox.SandboxRef, name string, opts ServiceActionOptions) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "stop", opts)
}

// SignalService sends a POSIX signal to a running service. It is supported by
// the pinned official SDK, although it is not part of the current API index.
func (c *Client) SignalService(ctx context.Context, ref sandbox.SandboxRef, name, signal string) error {
	const op = "signal Sprite service"
	target := (route{Path: "/services/signal"}).
		RejectIf(!validName(name) || strings.TrimSpace(signal) == "" || strings.ContainsRune(signal, 0), op, "")
	return c.jsonCall(ctx, ref, http.MethodPost, target, map[string]string{"name": name, "signal": signal}, op, nil)
}

func (c *Client) serviceAction(ctx context.Context, ref sandbox.SandboxRef, name, action string, opts ServiceActionOptions) (*ServiceLogStream, error) {
	op := action + " Sprite service"
	target := opts.apply(serviceRoute(name, op).Append("/"+action), op)
	return c.serviceStream(ctx, ref, http.MethodPost, target, op)
}

func (opts ServiceActionOptions) apply(target route, op string) route {
	query := url.Values{}
	if opts.Duration > 0 {
		query.Set("duration", opts.Duration.String())
	}
	if opts.Timeout > 0 {
		query.Set("timeout", opts.Timeout.String())
	}
	return target.RejectIf(opts.Duration < 0 || opts.Timeout < 0, op, "").WithQuery(query)
}

func (c *Client) serviceStream(ctx context.Context, ref sandbox.SandboxRef, method string, target route, op string) (*ServiceLogStream, error) {
	streamClient := c.http
	streamClient.Timeout = 0
	resp, err := c.send(ctx, &streamClient, method, c.verifyRoute(ctx, ref, target, op), "", nil, op)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	return &ServiceLogStream{body: resp.Body, scanner: scanner, requestID: responseRequestID(resp)}, nil
}

func serviceRoute(name, op string) route {
	return (route{Path: "/services/"}).RejectIf(!validName(name), op, "").Append(url.PathEscape(name))
}

func validateServiceSpec(spec ServiceSpec) error {
	command := sandbox.Command{Argv: append([]string{spec.Cmd}, spec.Args...), Dir: spec.Dir, Env: spec.Env}
	if strings.TrimSpace(spec.Cmd) == "" || sandbox.ValidateCommand(command) != nil {
		return httpwire.Invalid("validate Sprite service")
	}
	for _, need := range spec.Needs {
		if !validName(need) {
			return httpwire.Invalid("validate Sprite service")
		}
	}
	if spec.HTTPPort != nil && (*spec.HTTPPort < 1 || *spec.HTTPPort > 65535) {
		return httpwire.Invalid("validate Sprite service")
	}
	return nil
}
