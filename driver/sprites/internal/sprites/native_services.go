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

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

// Service describes a Sprites 2 service and its optional runtime status.
type Service struct {
	Process  *ServiceProcess  `json:"process,omitempty"`
	Endpoint *ServiceEndpoint `json:"endpoint,omitempty"`
	Needs    []string         `json:"needs,omitempty"`
	Runtime  *struct {
		Status string `json:"status"`
	} `json:"runtime,omitempty"`
}

// ServiceProcess defines the command and environment for a service.
type ServiceProcess struct {
	Argv []string          `json:"argv"`
	Cwd  string            `json:"cwd,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

// ServiceEndpoint identifies the protocol and port a service listens on.
type ServiceEndpoint struct {
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
}

// ServiceLogEvent is one event from a service log or control stream.
type ServiceLogEvent struct {
	Type      string `json:"type"`
	Data      string `json:"data"`
	Stream    string `json:"stream"`
	Timestamp int64  `json:"at_ms"`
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
		if event.Type == errorEvent {
			return nil, &sandbox.Error{Op: "Sprite service event", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: s.requestID}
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

// ListServices returns the services keyed by name.
func (c *Client) ListServices(ctx context.Context, ref sandbox.SandboxRef) (map[string]Service, error) {
	var response struct {
		Data map[string]Service `json:"data"`
	}
	if err := c.getJSON(ctx, ref, route{Path: "/services"}, "list Sprite services", &response); err != nil {
		return nil, err
	}
	return response.Data, nil
}

// GetService returns the service definition and runtime status.
func (c *Client) GetService(ctx context.Context, ref sandbox.SandboxRef, name string) (Service, error) {
	const op = "get Sprite service"
	var response struct {
		Data Service `json:"data"`
	}
	err := c.getJSON(ctx, ref, serviceRoute(name, op), op, &response)
	return response.Data, err
}

// CreateService creates or replaces a named service.
func (c *Client) CreateService(ctx context.Context, ref sandbox.SandboxRef, name string, spec Service) error {
	const op = "create Sprite service"
	target := serviceRoute(name, op).Check(validateServiceSpec(spec))
	spec.Runtime = nil
	var event struct {
		Type string `json:"type"`
	}
	resp, err := c.requestJSON(ctx, http.MethodPut, c.verifyRoute(ctx, ref, target, op), spec, "encode "+op)
	if err := decodeResponse(resp, err, &event, "decode "+op); err != nil {
		return err
	}
	if event.Type != "sprite" {
		return &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return nil
}

// DeleteService deletes a managed service. This endpoint is implemented by
// the official Go SDK even though it is not listed in every API index build.
func (c *Client) DeleteService(ctx context.Context, ref sandbox.SandboxRef, name string) error {
	const op = "delete Sprite service"
	target := serviceRoute(name, op)
	resp, err := c.request(ctx, http.MethodDelete, c.verifyRoute(ctx, ref, target, op), "", nil)
	if err != nil {
		return err
	}
	return drainSpritesResponse(resp, op)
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
func (c *Client) StartService(ctx context.Context, ref sandbox.SandboxRef, name string) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "start")
}

// RestartService restarts a service and returns its lifecycle/log stream.
func (c *Client) RestartService(ctx context.Context, ref sandbox.SandboxRef, name string) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "restart")
}

// StopService stops a service and returns its lifecycle/log stream.
func (c *Client) StopService(ctx context.Context, ref sandbox.SandboxRef, name string) (*ServiceLogStream, error) {
	return c.serviceAction(ctx, ref, name, "stop")
}

func (c *Client) serviceAction(ctx context.Context, ref sandbox.SandboxRef, name, action string) (*ServiceLogStream, error) {
	op := action + " Sprite service"
	target := serviceRoute(name, op).Append("/" + action)
	return c.serviceStream(ctx, ref, http.MethodPost, target, op)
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

func validateServiceSpec(spec Service) error {
	if spec.Process == nil {
		return httpwire.Invalid("validate Sprite service")
	}
	cmd := sandbox.Command{Argv: spec.Process.Argv, Dir: spec.Process.Cwd, Env: spec.Process.Env}
	if sandbox.ValidateCommand(cmd) != nil || strings.TrimSpace(cmd.Argv[0]) == "" {
		return httpwire.Invalid("validate Sprite service")
	}
	for _, need := range spec.Needs {
		if !validName(need) {
			return httpwire.Invalid("validate Sprite service")
		}
	}
	if spec.Endpoint != nil && (spec.Endpoint.Port < 1 || spec.Endpoint.Port > 65535) {
		return httpwire.Invalid("validate Sprite service")
	}
	return nil
}
