// Package munito implements the sandbox provider contract for Munito AI.
package munito

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

const (
	// Provider is the stable provider identifier stored in SandboxRef.
	Provider = "munito"
	// DefaultEndpoint is Munito's documented sandbox API endpoint.
	DefaultEndpoint = "https://api.munito.ai/sandboxes/v1"
)

// Config configures the Munito API endpoint and credentials.
type Config struct {
	APIKey string

	Endpoint   string
	HTTPClient *http.Client
}

// Client is safe for concurrent use. It does not keep a local sandbox or
// command registry; all state lives with Munito and with the caller.
type Client struct {
	apiKey string

	endpoint string
	http     http.Client
}

var (
	_ sandbox.Provider = (*Client)(nil)
	_ sandbox.Streamer = (*Client)(nil)
)

// New validates connection configuration without making a network request.
// APIKey may be empty so fixture transports and caller-managed authentication
// can be used; production requests without credentials are rejected by Munito.
func New(config Config) (*Client, error) {
	endpoint, err := httpwire.Endpoint(cmp.Or(config.Endpoint, DefaultEndpoint), "configure Munito client")
	if err != nil {
		return nil, err
	}
	return &Client{
		apiKey:   config.APIKey,
		endpoint: endpoint,
		http:     httpwire.Client(config.HTTPClient, 0),
	}, nil
}

// CreateOptions configures Munito templates, compute, persistence, and networking.
type CreateOptions struct {
	RequestID string
	Template  string
	// GPU requests one or more whole NVIDIA L4 GPUs. GPU sandboxes are
	// ephemeral and cannot use custom templates, private networks, persistence,
	// pause, resume, or fork.
	GPU            *GPUOptions
	Size           string
	VCPUs          int
	MemoryMiB      int
	DiskGiB        int
	TimeoutSeconds int
	Env            map[string]string
	Metadata       map[string]string
	Internet       *bool
	// Command is sent as Munito's argument-vector form. It does not invoke a
	// shell implicitly.
	Command     []string
	Shell       string
	Persistent  *bool
	PublicPorts []int
	SSHKeys     []string
	Networks    []string
	Hostname    string
}

type createRequest struct {
	Template       string            `json:"template,omitempty"`
	GPU            *GPUOptions       `json:"gpu,omitempty"`
	Size           string            `json:"size,omitempty"`
	VCPUs          int               `json:"vcpus,omitempty"`
	MemoryMiB      int               `json:"memory_mib,omitempty"`
	DiskGiB        int               `json:"disk_gib,omitempty"`
	TimeoutSeconds int               `json:"timeout,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Internet       *bool             `json:"internet,omitempty"`
	Command        any               `json:"command,omitempty"`
	Persistent     *bool             `json:"persistent,omitempty"`
	PublicPorts    []int             `json:"public_ports,omitempty"`
	SSHKeys        []string          `json:"ssh_keys,omitempty"`
	Networks       []string          `json:"networks,omitempty"`
	Hostname       string            `json:"hostname,omitempty"`
}

func (o CreateOptions) request() (createRequest, error) {
	if o.RequestID != "" && strings.TrimSpace(o.RequestID) == "" {
		return createRequest{}, invalid("create Munito sandbox", "request ID is blank")
	}
	if o.VCPUs < 0 || o.MemoryMiB < 0 || o.DiskGiB < 0 || o.TimeoutSeconds < 0 {
		return createRequest{}, invalid("create Munito sandbox", "numeric settings cannot be negative")
	}
	if len(o.Command) != 0 && o.Shell != "" {
		return createRequest{}, invalid("create Munito sandbox", "Command and Shell are mutually exclusive")
	}
	if err := validateGPUCreate(o); err != nil {
		return createRequest{}, err
	}
	request := createRequest{
		Template: o.Template, GPU: o.GPU, Size: o.Size, VCPUs: o.VCPUs, MemoryMiB: o.MemoryMiB,
		DiskGiB: o.DiskGiB, TimeoutSeconds: o.TimeoutSeconds, Env: o.Env,
		Metadata: o.Metadata, Internet: o.Internet, Persistent: o.Persistent,
		PublicPorts: o.PublicPorts, SSHKeys: o.SSHKeys, Networks: o.Networks, Hostname: o.Hostname,
	}
	if len(o.Command) > 0 {
		request.Command = o.Command
	} else if o.Shell != "" {
		request.Command = o.Shell
	}
	return request, nil
}

// Create provisions a default Munito sandbox. Persist RequestID before the
// call to use it as Munito's idempotency key.
func (c *Client) Create(ctx context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	return c.CreateWithOptions(ctx, CreateOptions{RequestID: opts.RequestID})
}

// CreateWithOptions creates a sandbox with Munito's native settings.
func (c *Client) CreateWithOptions(ctx context.Context, opts CreateOptions) (sandbox.SandboxRef, error) {
	request, validation := opts.request()
	target := route{Path: "/sandboxes", Err: validation}
	resp, err := c.requestJSON(ctx, http.MethodPost, target, request, "encode Munito create", opts.RequestID)
	var record sandboxRecord
	if err := decodeReply(resp, err, &record); err != nil {
		return sandbox.SandboxRef{}, err
	}
	if strings.TrimSpace(record.ID) == "" {
		return sandbox.SandboxRef{}, &sandbox.Error{Op: "create Munito sandbox", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return sandboxRef(record.ID), nil
}

// Status reads Munito's sandbox record without waking it.
func (c *Client) Status(ctx context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	record, err := jsonGet[sandboxRecord](ctx, c, sandboxRoute(ref))
	if err != nil {
		return sandbox.Status{}, err
	}
	return sandbox.Status{Native: record.Status, State: httpwire.NormalizeState(sandbox.State(strings.ToLower(record.Status)))}, nil
}

// Delete removes the remote sandbox and succeeds for absent sandboxes.
func (c *Client) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	return deleteIfAbsent(ctx, c, sandboxRoute(ref))
}

// Exec captures up to 1 MiB per stream, including for nonzero exits.
func (c *Client) Exec(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	return execwire.Collect(ctx, c, ref, cmd)
}

// ExecStream forwards stdout and stderr separately. Disconnecting ends the
// foreground command.
func (c *Client) ExecStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	target := sandboxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Append("/exec")
	payload := execRequest{Command: cmd.Argv, CWD: cmd.Dir, Env: cmd.Env, Stream: true}
	resp, err := c.requestJSON(ctx, http.MethodPost, target, payload, "encode Munito command", "")
	return execwire.ReadResponse(resp, err, 1<<20, func(event execEvent) (execwire.Frame, error) {
		return event.frame(resp)
	}, stdout, stderr, func(writing bool, err error) error {
		if writing {
			return streamError("write Munito command output", resp, err)
		}
		if err == io.EOF {
			err = errors.New("stream ended before exit event")
		}
		return streamError("read Munito command stream", resp, err)
	})
}

func (e execEvent) frame(resp *http.Response) (execwire.Frame, error) {
	frame := execwire.Frame{Type: e.Type}
	data, err := e.bytes()
	if err != nil {
		return frame, streamError("decode Munito command output", resp, err)
	}
	switch e.Type {
	case "start":
		frame.Ignore = true
	case "stdout", "stderr":
		frame.Data, frame.Ignore = data, len(data) == 0
	case "truncated":
		frame.Ignore = true
		frame.Result.StderrTruncated = e.Stream == "stderr"
		frame.Result.StdoutTruncated = !frame.Result.StderrTruncated
	case "exit":
		if e.ExitCode == nil {
			return frame, streamError("read Munito command exit", resp, errors.New("exit event has no exit_code"))
		}
		frame.Result = sandbox.Result{ExitCode: e.ExitCode, StdoutTruncated: e.StdoutTruncated || e.Truncated, StderrTruncated: e.StderrTruncated || e.Truncated}
	case "error":
		return frame, streamError("Munito command stream", resp, errors.New(e.ErrorMessage()))
	default:
		return frame, streamError("read Munito command stream", resp, fmt.Errorf("unknown event type %q", e.Type))
	}
	return frame, nil
}

// ReadFile streams the raw bytes of a file into dst. Munito treats relative
// paths as relative to /workspace and does not transcode text or binary data.
func (c *Client) ReadFile(ctx context.Context, ref sandbox.SandboxRef, file string, dst io.Writer) error {
	response, err := c.request(ctx, http.MethodGet, fileRoute(ref, file, dst != nil), nil, nil)
	return httpwire.CopyReply(response, err, dst, &sandbox.Error{Op: "read Munito file", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown})
}

// WriteFile streams bytes, creates missing parent directories, and replaces existing files.
func (c *Client) WriteFile(ctx context.Context, ref sandbox.SandboxRef, file string, src io.Reader) error {
	target := fileRoute(ref, file, src != nil)
	return httpwire.CloseResponse(c.request(ctx, http.MethodPut, target, http.Header{"Content-Type": {"application/octet-stream"}}, src))
}

func fileRoute(ref sandbox.SandboxRef, file string, hasIO bool) route {
	return sandboxRoute(ref).RejectIf(!hasIO || strings.TrimSpace(file) == "" || strings.ContainsRune(file, 0),
		"access Munito file", "path and I/O handle are required").
		Append("/files/content").WithQuery(url.Values{"path": {file}})
}

type execRequest struct {
	Command []string          `json:"command"`
	CWD     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout int               `json:"timeout,omitempty"`
	Stream  bool              `json:"stream,omitempty"`
}

type execEvent struct {
	Type            string          `json:"type"`
	Data            json.RawMessage `json:"data,omitempty"`
	Base64          string          `json:"base64,omitempty"`
	Stream          string          `json:"stream,omitempty"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	Truncated       bool            `json:"truncated,omitempty"`
	StdoutTruncated bool            `json:"stdout_truncated,omitempty"`
	StderrTruncated bool            `json:"stderr_truncated,omitempty"`
	Error           json.RawMessage `json:"error,omitempty"`
}

func (e execEvent) bytes() ([]byte, error) {
	if e.Base64 != "" {
		return base64.StdEncoding.DecodeString(e.Base64)
	}
	return decodeJSONBytes(e.Data, "event data is not a string or base64 value")
}

func (e execEvent) ErrorMessage() string {
	if len(e.Error) == 0 {
		return "provider returned a command error"
	}
	var object struct {
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	fallback := string(e.Error)
	if json.Unmarshal(e.Error, &object) == nil {
		return cmp.Or(object.Message, object.Detail, fallback)
	}
	return fallback
}

// BackgroundCommand contains the provider's detached-command state. Output in
// GetCommand is the delta requested by the supplied offsets.
type BackgroundCommand struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Stdout          []byte `json:"stdout,omitempty"`
	Stderr          []byte `json:"stderr,omitempty"`
	StdoutBytes     int64  `json:"stdout_bytes,omitempty"`
	StderrBytes     int64  `json:"stderr_bytes,omitempty"`
	StdoutTruncated bool   `json:"stdout_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
}

// UnmarshalJSON decodes text and byte arrays while retaining the adapter's
// byte-oriented API and combining stream-specific and shared truncation flags.
func (c *BackgroundCommand) UnmarshalJSON(data []byte) error {
	type command BackgroundCommand
	var wire struct {
		command
		Stdout    json.RawMessage `json:"stdout"`
		Stderr    json.RawMessage `json:"stderr"`
		Truncated bool            `json:"truncated"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	const invalidOutput = "command output is not a string or byte value"
	stdout, err := decodeJSONBytes(wire.Stdout, invalidOutput)
	if err != nil {
		return err
	}
	stderr, err := decodeJSONBytes(wire.Stderr, invalidOutput)
	if err != nil {
		return err
	}
	*c = BackgroundCommand(wire.command)
	c.Stdout, c.Stderr = stdout, stderr
	c.StdoutTruncated = c.StdoutTruncated || wire.Truncated
	c.StderrTruncated = c.StderrTruncated || wire.Truncated
	return nil
}

func decodeJSONBytes(raw json.RawMessage, message string) ([]byte, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return []byte(text), nil
	}
	var value []byte
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, nil
	}
	return nil, errors.New(message)
}

// StartCommand launches a detached command. Poll its reference with GetCommand.
func (c *Client) StartCommand(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.CommandRef, error) {
	return c.StartCommandWithOptions(ctx, ref, cmd, BackgroundOptions{})
}

// BackgroundOptions controls provider-native detached command behavior.
type BackgroundOptions struct {
	TimeoutSeconds int
}

// StartCommandWithOptions starts a detached command with an optional timeout.
func (c *Client) StartCommandWithOptions(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, opts BackgroundOptions) (sandbox.CommandRef, error) {
	target := sandboxRoute(ref).Check(sandbox.ValidateCommand(cmd)).RejectIf(opts.TimeoutSeconds < 0,
		"start Munito background command", "timeout cannot be negative").Append("/commands")
	payload := execRequest{Command: cmd.Argv, CWD: cmd.Dir, Env: cmd.Env, Timeout: opts.TimeoutSeconds}
	command, err := jsonCall[BackgroundCommand](ctx, c, http.MethodPost, target, "encode Munito background command", payload)
	if err != nil {
		return sandbox.CommandRef{}, err
	}
	if strings.TrimSpace(command.ID) == "" {
		return sandbox.CommandRef{}, &sandbox.Error{Op: "start Munito background command", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return sandbox.CommandRef{Sandbox: ref, ID: command.ID}, nil
}

// GetCommand retrieves a detached command. stdoutOffset/stderrOffset are
// byte cursors; zero asks for all output retained by Munito.
func (c *Client) GetCommand(ctx context.Context, ref sandbox.CommandRef, stdoutOffset, stderrOffset int64) (BackgroundCommand, error) {
	target := commandRoute(ref).RejectIf(stdoutOffset < 0 || stderrOffset < 0,
		"get Munito background command", "output offsets cannot be negative")
	values := url.Values{}
	if stdoutOffset != 0 {
		values.Set("stdout", strconv.FormatInt(stdoutOffset, 10))
	}
	if stderrOffset != 0 {
		values.Set("stderr", strconv.FormatInt(stderrOffset, 10))
	}
	return jsonGet[BackgroundCommand](ctx, c, target.WithQuery(values))
}

// ListCommands lists detached commands without output, newest first.
func (c *Client) ListCommands(ctx context.Context, ref sandbox.SandboxRef) ([]BackgroundCommand, error) {
	return list[BackgroundCommand](ctx, c, sandboxRoute(ref).Append("/commands"), "decode Munito background commands", "data")
}

// SignalCommand sends a Unix signal to a detached command.
func (c *Client) SignalCommand(ctx context.Context, ref sandbox.CommandRef, signal int) (BackgroundCommand, error) {
	target := commandRoute(ref).RejectIf(signal < 1 || signal > 64,
		"signal Munito background command", "signal must be between 1 and 64").Append("/signal")
	return jsonCall[BackgroundCommand](ctx, c, http.MethodPost, target, "encode Munito command signal", map[string]int{"signal": signal})
}

// DeleteCommand kills a detached command and discards its output, succeeding if absent.
func (c *Client) DeleteCommand(ctx context.Context, ref sandbox.CommandRef) error {
	return deleteIfAbsent(ctx, c, commandRoute(ref))
}

// Pause saves a persistent sandbox's disk and memory and stops its machine.
func (c *Client) Pause(ctx context.Context, ref sandbox.SandboxRef) (sandbox.SandboxRef, error) {
	return c.lifecycle(ctx, ref, sandboxRoute(ref).Append("/pause"), nil)
}

// Resume restores a paused persistent sandbox's disk, processes, and memory.
// Open network connections and API-managed background commands do not survive.
func (c *Client) Resume(ctx context.Context, ref sandbox.SandboxRef, opts ResumeOptions) (sandbox.SandboxRef, error) {
	target := lifecycleRoute(ref, "/resume", "resume Munito sandbox", opts.TimeoutSeconds)
	var body any
	if opts.TimeoutSeconds != 0 {
		body = map[string]int{"timeout": opts.TimeoutSeconds}
	}
	return c.lifecycle(ctx, ref, target, body)
}

type ResumeOptions struct{ TimeoutSeconds int }

func (c *Client) ResumeSandbox(ctx context.Context, ref sandbox.SandboxRef) error {
	_, err := c.Resume(ctx, ref, ResumeOptions{})
	return err
}

// ForkOptions selects the number and lifetime of native Munito forks.
type ForkOptions struct {
	Count          int
	TimeoutSeconds int
	Persistent     *bool
	// Memory defaults to provider behavior. False forks the disk and starts a fresh process tree.
	Memory *bool
}

// Fork creates independent sandboxes from saved state. The provider creates
// all requested forks or none, assigning each a new identity.
func (c *Client) Fork(ctx context.Context, ref sandbox.SandboxRef, opts ForkOptions) ([]sandbox.SandboxRef, error) {
	target := sandboxRoute(ref).RejectIf(opts.Count < 0 || opts.TimeoutSeconds < 0,
		"fork Munito sandbox", "count and timeout cannot be negative").Append("/fork")
	request := struct {
		Count          int   `json:"count,omitempty"`
		TimeoutSeconds int   `json:"timeout,omitempty"`
		Persistent     *bool `json:"persistent,omitempty"`
		Memory         *bool `json:"memory,omitempty"`
	}{opts.Count, opts.TimeoutSeconds, opts.Persistent, opts.Memory}
	raw, err := jsonCall[json.RawMessage](ctx, c, http.MethodPost, target, "encode Munito fork", request)
	if err != nil {
		return nil, err
	}
	var records []sandboxRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		var envelope struct {
			Data      []sandboxRecord `json:"data"`
			Sandboxes []sandboxRecord `json:"sandboxes"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, &sandbox.Error{Op: "decode Munito fork", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
		}
		records = envelope.Data
		if len(records) == 0 {
			records = envelope.Sandboxes
		}
	}
	refs := make([]sandbox.SandboxRef, 0, len(records))
	for _, record := range records {
		if strings.TrimSpace(record.ID) == "" {
			return nil, &sandbox.Error{Op: "decode Munito fork", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
		}
		refs = append(refs, sandboxRef(record.ID))
	}
	return refs, nil
}

// SetTimeout updates a running sandbox's timeout in seconds.
func (c *Client) SetTimeout(ctx context.Context, ref sandbox.SandboxRef, seconds int) (sandbox.SandboxRef, error) {
	target := lifecycleRoute(ref, "/timeout", "set Munito sandbox timeout", seconds)
	return c.lifecycle(ctx, ref, target, map[string]int{"timeout": seconds})
}

func lifecycleRoute(ref sandbox.SandboxRef, suffix, op string, seconds int) route {
	if seconds < 0 {
		return route{Err: invalid(op, "timeout cannot be negative")}
	}
	return sandboxRoute(ref).Append(suffix)
}

func (c *Client) lifecycle(ctx context.Context, ref sandbox.SandboxRef, target route, value any) (sandbox.SandboxRef, error) {
	record, err := jsonCall[sandboxRecord](ctx, c, http.MethodPost, target, "encode Munito lifecycle request", value)
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	return sandboxRef(cmp.Or(record.ID, ref.ID)), nil
}

type sandboxRecord struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func sandboxRef(id string) sandbox.SandboxRef {
	return sandbox.SandboxRef{Provider: Provider, ID: id}
}

type route = httpwire.Route

func sandboxRoute(ref sandbox.SandboxRef) route {
	return route{Path: "/sandboxes/" + url.PathEscape(ref.ID), Err: sandbox.ValidateRef(ref, Provider)}.
		RejectIf(!httpwire.ValidSegment(ref.ID), "route Munito sandbox", "invalid sandbox ID")
}

func commandRoute(ref sandbox.CommandRef) route {
	return sandboxRoute(ref.Sandbox).
		RejectIf(strings.TrimSpace(ref.ID) == "" || !httpwire.ValidSegment(ref.ID), "route Munito command", "invalid command ID").
		Append("/commands/" + url.PathEscape(ref.ID))
}

func invalid(op, message string) error {
	return &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched, Cause: errors.New(message)}
}

func streamError(op string, response *http.Response, cause error) error {
	return &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: response.Header.Get("X-Request-ID"), Cause: cause}
}

func (c *Client) doJSON(ctx context.Context, method string, target route, dst any) error {
	response, err := c.request(ctx, method, target, nil, nil)
	return decodeReply(response, err, dst)
}

func decodeReply(response *http.Response, err error, dst any) error {
	failure := sandbox.Error{Op: "decode Munito response", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	return httpwire.DecodeJSONReply(response, err, dst, failure, httpwire.JSONReplyOptions{AllowNoContent: true, DrainUnused: true})
}

func (c *Client) requestJSON(ctx context.Context, method string, target route, value any, encodeOp, requestID string) (*http.Response, error) {
	body, err := target.EncodeJSON(value, encodeOp)
	headers := http.Header{"Content-Type": {"application/json"}}
	if requestID != "" {
		headers.Set("Idempotency-Key", requestID)
	}
	return c.request(ctx, method, target.Check(err), headers, body)
}

func jsonGet[T any](ctx context.Context, c *Client, target route) (T, error) {
	var result T
	err := c.doJSON(ctx, http.MethodGet, target, &result)
	return result, err
}

func jsonCall[T any](ctx context.Context, c *Client, method string, target route, encodeOp string, value any) (T, error) {
	var result T
	resp, err := c.requestJSON(ctx, method, target, value, encodeOp, "")
	err = decodeReply(resp, err, &result)
	return result, err
}

func deleteIfAbsent(ctx context.Context, c *Client, target route) error {
	return httpwire.IgnoreNotFound(c.doJSON(ctx, http.MethodDelete, target, nil))
}

func list[T any](ctx context.Context, c *Client, target route, decodeOp string, keys ...string) ([]T, error) {
	raw, err := jsonGet[json.RawMessage](ctx, c, target)
	if err != nil {
		return nil, err
	}
	items, err := decodeList[T](raw, keys...)
	if err != nil {
		return nil, &sandbox.Error{Op: decodeOp, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
	}
	return items, nil
}

func (c *Client) request(ctx context.Context, method string, target route, headers http.Header, body io.Reader) (*http.Response, error) {
	ctx = cmp.Or(ctx, context.Background())
	target.Path = c.endpoint + target.Path
	response, err := httpwire.Send(ctx, &c.http, method, target, body,
		httpwire.RequestHeaders{Values: headers, BearerToken: c.apiKey},
		httpwire.ResponsePolicy{
			Operation: "request Munito", ReadFailureOutcome: sandbox.Rejected,
			Rejection: func(_ *http.Request, resp *http.Response) error { return responseError(resp) },
		})
	var failure *sandbox.Error
	if (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) &&
		errors.As(err, &failure) && failure.Outcome != sandbox.NotDispatched {
		failure.Outcome = sandbox.Unknown
	}
	return response, err
}

func responseError(response *http.Response) error {
	message := response.Status
	var problem struct {
		Detail  string `json:"detail"`
		Title   string `json:"title"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&problem) == nil {
		message = cmp.Or(problem.Detail, problem.Message, problem.Title, problem.Code, message)
	}
	kind := httpwire.StatusKind(response.StatusCode, sandbox.ErrUnknown)
	switch response.StatusCode {
	case http.StatusUnprocessableEntity:
		kind = sandbox.ErrInvalid
	case http.StatusConflict:
		if strings.Contains(message, "sandbox_not_running") || strings.Contains(message, "sandbox_paused") ||
			strings.Contains(message, "sandbox_not_persistent") || strings.Contains(message, "sandbox_not_paused") {
			kind = sandbox.ErrState
		}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		kind = sandbox.ErrTemporary
	}
	return &sandbox.Error{
		Op: "request Munito", Kind: kind, Outcome: sandbox.Rejected,
		RequestID: response.Header.Get("X-Request-ID"), Cause: errors.New(message),
	}
}
