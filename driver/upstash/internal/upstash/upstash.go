// Package upstash implements the sandbox contract for Upstash Box.
package upstash

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

const (
	Provider            = "upstash"
	DefaultBaseURL      = "https://us-east-1.box.upstash.com"
	DefaultMaxFileBytes = 64 << 20
	workspaceRoot       = "/workspace/home"
	exitMarker          = "event: exit\n"
	errorMarker         = "event: error\n"
	maxMarker           = len(errorMarker)
)

type Config struct {
	APIKey          string
	BaseURL         string
	HTTPClient      *http.Client
	WebSocketDialer *websocket.Dialer

	PollInterval  time.Duration
	CreateTimeout time.Duration
	MaxFileBytes  int64
}
type Client struct {
	apiKey        string
	baseURL       string
	httpClient    *http.Client
	wsDialer      websocket.Dialer
	pollInterval  time.Duration
	createTimeout time.Duration
	maxFileBytes  int64
}

func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, &sandbox.Error{Op: "create upstash client", Kind: sandbox.ErrAuth, Outcome: sandbox.NotDispatched}
	}
	endpoint, err := httpwire.Endpoint(cmp.Or(cfg.BaseURL, DefaultBaseURL), "create upstash client")
	if err != nil {
		return nil, err
	}
	return &Client{
		apiKey:        cfg.APIKey,
		baseURL:       endpoint,
		httpClient:    new(httpwire.Client(cfg.HTTPClient, 0)),
		wsDialer:      *cmp.Or(cfg.WebSocketDialer, websocket.DefaultDialer),
		pollInterval:  cmp.Or(max(cfg.PollInterval, 0), 200*time.Millisecond),
		createTimeout: cmp.Or(max(cfg.CreateTimeout, 0), 5*time.Minute),
		maxFileBytes:  cmp.Or(max(cfg.MaxFileBytes, 0), DefaultMaxFileBytes),
	}, nil
}

type CreateOptions struct {
	RequestID     string                       `json:"-"`
	Name          string                       `json:"name,omitempty"`
	Runtime       string                       `json:"runtime,omitempty"`
	Size          string                       `json:"size,omitempty"`
	KeepAlive     bool                         `json:"keep_alive,omitempty"`
	InitCommand   string                       `json:"init_command,omitempty"`
	Env           map[string]string            `json:"env_vars,omitempty"`
	Labels        []string                     `json:"labels,omitempty"`
	NetworkPolicy *NetworkPolicy               `json:"network_policy,omitempty"`
	AttachHeaders map[string]map[string]string `json:"attach_headers,omitempty"`
}

func (c *Client) CreateWithHeaders(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
	return c.CreateWithOptions(ctx, CreateOptions{RequestID: opts.RequestID, AttachHeaders: headers})
}

type RestoreOptions = CreateOptions
type NetworkPolicy struct {
	Mode           string
	AllowedDomains []string
	AllowedCIDRs   []string
	DeniedCIDRs    []string
}

func (c *Client) Create(ctx context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	return c.CreateWithOptions(ctx, CreateOptions{RequestID: opts.RequestID})
}
func (c *Client) CreateWithOptions(ctx context.Context, opts CreateOptions) (sandbox.SandboxRef, error) {
	const op = "create upstash box"
	target := route{Path: "/v2/box"}.Check(validatePolicy(opts.NetworkPolicy)).Check(unsupportedIf(opts.RequestID != "", op))
	return c.createBox(ctx, target, opts, op, op)
}
func (c *Client) CreateFromSnapshot(ctx context.Context, snapshotID string, opts RestoreOptions) (sandbox.SandboxRef, error) {
	const op = "restore upstash snapshot"
	target := route{Path: "/v2/box/from-snapshot"}.Check(validatePolicy(opts.NetworkPolicy)).
		RejectIf(strings.TrimSpace(snapshotID) == "" || strings.ContainsRune(snapshotID, 0), op, "").
		Check(unsupportedIf(opts.RequestID != "", op))
	body := struct {
		CreateOptions
		SnapshotID string `json:"snapshot_id"`
	}{CreateOptions: opts, SnapshotID: snapshotID}
	return c.createBox(ctx, target, body, op, "create upstash box from snapshot")
}
func (c *Client) Status(ctx context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	data, err := boxValue[struct {
		Status string `json:"status"`
	}](c, ctx, http.MethodGet, boxRoute(ref).Append("/status"), nil)
	if err != nil {
		return sandbox.Status{}, err
	}
	return statusFor(data.Status), nil
}
func (c *Client) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	return httpwire.IgnoreNotFound(c.doJSON(ctx, http.MethodDelete, boxRoute(ref), nil, nil))
}
func (c *Client) Pause(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.transition(ctx, ref, "pause")
}
func (c *Client) Resume(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.transition(ctx, ref, "resume")
}
func (c *Client) ResumeSandbox(ctx context.Context, ref sandbox.SandboxRef) error {
	return c.Resume(ctx, ref)
}
func (c *Client) transition(ctx context.Context, ref sandbox.SandboxRef, state string) error {
	return c.doJSON(ctx, http.MethodPost, boxRoute(ref).Append("/"+state), nil, nil)
}
func (c *Client) Exec(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	return execwire.Collect(ctx, c, ref, cmd)
}
func (c *Client) ExecBuffered(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	target := execHTTPRoute(ref, cmd, "exec upstash box").Append("/exec")
	data, err := boxValue[execResponse](c, ctx, http.MethodPost, target, execHTTPBody(cmd))
	if err != nil {
		return sandbox.Result{}, err
	}
	var output execwire.CapturedOutput
	_, _ = output.Stdout.Write([]byte(data.Output))
	_, _ = output.Stderr.Write([]byte(data.Error))
	result := output.Result(sandbox.Result{ExitCode: data.ExitCode})
	if data.ExitCode == nil {
		return result, &sandbox.Error{Op: "exec upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return result, nil
}
func (c *Client) ExecCombinedStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	const op = "stream upstash box"
	target := execHTTPRoute(ref, cmd, op).Append("/exec-stream")
	resp, err := c.requestJSON(ctx, http.MethodPost, target, execHTTPBody(cmd), op)
	if err != nil {
		return sandbox.Result{}, err
	}
	defer resp.Body.Close()
	var capture execwire.CapturedOutput
	var output io.Writer = &capture.Stdout
	if stdout != nil {
		output = io.MultiWriter(stdout, output)
	}
	exit, err := consumeStream(resp.Body, output)
	return capture.Result(sandbox.Result{ExitCode: exit}), err
}
func unsupportedIf(unsupported bool, op string) error {
	if unsupported {
		return &sandbox.Error{Op: op, Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return nil
}
func execHTTPRoute(ref sandbox.SandboxRef, cmd sandbox.Command, op string) route {
	return boxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Check(unsupportedIf(len(cmd.Env) != 0, op))
}
func execHTTPBody(cmd sandbox.Command) any {
	return struct {
		Command []string `json:"command"`
		Folder  string   `json:"folder,omitempty"`
	}{cmd.Argv, cmd.Dir}
}

type Snapshot struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BoxID     string `json:"box_id"`
	SizeBytes int64  `json:"size_bytes"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"created_at"`
}

func (c *Client) CreateSnapshot(ctx context.Context, ref sandbox.SandboxRef, name string) (Snapshot, error) {
	const op = "create upstash snapshot"
	target := boxRoute(ref).RejectIf(strings.TrimSpace(name) == "" || strings.ContainsRune(name, 0), op, "").Append("/snapshots")
	snapshot, err := boxValue[Snapshot](c, ctx, http.MethodPost, target, map[string]string{"name": name})
	if err != nil {
		return Snapshot{}, err
	}
	deadline := time.Now().Add(c.createTimeout)
	for snapshot.Status == "creating" {
		if time.Now().After(deadline) {
			return snapshot, &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
		}
		if err := sleepContext(ctx, c.pollInterval); err != nil {
			return snapshot, err
		}
		list, err := c.ListSnapshots(ctx, ref)
		if err != nil {
			return snapshot, err
		}
		for _, candidate := range list {
			if candidate.ID == snapshot.ID {
				snapshot = candidate
				break
			}
		}
	}
	if snapshot.Status == "error" {
		return snapshot, &sandbox.Error{Op: op, Kind: sandbox.ErrState, Outcome: sandbox.Confirmed}
	}
	return snapshot, nil
}
func (c *Client) ListSnapshots(ctx context.Context, ref sandbox.SandboxRef) ([]Snapshot, error) {
	data, err := boxValue[struct {
		Snapshots []Snapshot `json:"snapshots"`
	}](c, ctx, http.MethodGet, boxRoute(ref).Append("/snapshots"), nil)
	if err != nil {
		return nil, err
	}
	return data.Snapshots, nil
}
func (c *Client) DeleteSnapshot(ctx context.Context, ref sandbox.SandboxRef, snapshotID string) error {
	target := boxRoute(ref).RejectIf(strings.TrimSpace(snapshotID) == "" || strings.ContainsRune(snapshotID, 0), "delete upstash snapshot", "").
		Append("/snapshots/" + pathID(snapshotID))
	return c.doJSON(ctx, http.MethodDelete, target, nil, nil)
}

type boxData struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (c *Client) createBox(ctx context.Context, target route, body any, unknownOp, stateOp string) (sandbox.SandboxRef, error) {
	data, err := boxValue[boxData](c, ctx, http.MethodPost, target, body)
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	ref := data.ref()
	if data.ID == "" {
		return ref, &sandbox.Error{Op: unknownOp, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	if data.Status == "error" {
		return ref, &sandbox.Error{Op: stateOp, Kind: sandbox.ErrState, Outcome: sandbox.Confirmed}
	}
	return ref, nil
}

type execResponse struct {
	ExitCode *int   `json:"exit_code"`
	Output   string `json:"output"`
	Error    string `json:"error"`
}

func (data boxData) ref() sandbox.SandboxRef {
	return sandbox.SandboxRef{Provider: Provider, ID: data.ID, Name: data.Name}
}
func (policy NetworkPolicy) MarshalJSON() ([]byte, error) {
	body := map[string]any{"mode": policy.Mode}
	if policy.Mode == "custom" {
		body["allowed_domains"] = policy.AllowedDomains
		body["allowed_cidrs"] = policy.AllowedCIDRs
		body["denied_cidrs"] = policy.DeniedCIDRs
	}
	return json.Marshal(body)
}

var boxStates = map[string]sandbox.State{
	"creating": sandbox.Pending,
	"running":  sandbox.Running,
	"idle":     sandbox.Running,
	"paused":   sandbox.Paused,
	"error":    sandbox.Failed,
}

func statusFor(native string) sandbox.Status {
	return sandbox.Status{Native: native, State: cmp.Or(boxStates[native], sandbox.UnknownState)}
}
func resolvePath(path string) (string, error) {
	if path == "" || strings.ContainsRune(path, 0) {
		return "", httpwire.Invalid("validate upstash file path")
	}
	if strings.HasPrefix(path, "/") {
		return path, nil
	}
	return workspaceRoot + "/" + path, nil
}
func pathID(value string) string { return url.PathEscape(value) }
func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return &sandbox.Error{Op: "wait for upstash operation", Kind: sandbox.ErrTemporary, Outcome: sandbox.NotDispatched, Cause: ctx.Err()}
	case <-timer.C:
		return nil
	}
}

func (c *Client) doJSON(ctx context.Context, method string, target route, body, out any) error {
	op := operationName(method, target.Path)
	resp, err := c.requestJSON(ctx, method, target, body, op)
	failure := sandbox.Error{Op: op, Kind: sandbox.ErrTemporary, Outcome: httpwire.ResponseOutcome(method)}
	return httpwire.DecodeJSONReply(resp, err, out, failure, httpwire.JSONReplyOptions{AllowNoContent: true})
}

func (c *Client) requestJSON(ctx context.Context, method string, target route, body any, responseOp string) (*http.Response, error) {
	encoded, err := target.EncodeJSON(body, operationName(method, target.Path))
	return c.request(ctx, method, target.Check(err), httpwire.JSONContentType(encoded), encoded, responseOp)
}

func (c *Client) request(ctx context.Context, method string, target route, contentType string, reader io.Reader, responseOp string) (*http.Response, error) {
	op := operationName(method, target.Path)
	headers := httpwire.RequestHeaders{
		ContentType: contentType,
		Values:      http.Header{"X-Box-Api-Key": {c.apiKey}, "Accept": {"application/json"}},
	}
	target.Path = c.baseURL + target.Path
	return httpwire.Send(ctx, c.httpClient, method, target, reader, headers, httpwire.ResponsePolicy{
		Operation: op, ReadFailureOutcome: sandbox.NotDispatched,
		Rejection: func(_ *http.Request, resp *http.Response) error {
			return responseError(responseOp, resp, method != http.MethodGet)
		},
	})
}

const paidPlanRequired = "Creating new Boxes requires a paid plan. You can still use your existing Boxes."

func responseError(op string, resp *http.Response, mutation bool) error {
	message := ""
	if resp.Body != nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var payload struct {
			Error string `json:"error"`
		}
		message = strings.TrimSpace(string(body))
		if json.Unmarshal(body, &payload) == nil {
			message = cmp.Or(payload.Error, message)
		}
	}
	kind := httpwire.StatusKind(resp.StatusCode, sandbox.ErrTemporary)

	// Only expose a recognized diagnostic. Other response bodies may contain secrets.
	if resp.StatusCode == http.StatusForbidden && message == paidPlanRequired {
		op += " (Upstash requires a paid plan to create new boxes)"
	}
	outcome := sandbox.Rejected
	if resp.StatusCode >= 500 || (mutation && resp.StatusCode == http.StatusRequestTimeout) {
		outcome = sandbox.Unknown
	}
	message = cmp.Or(message, fmt.Sprintf("upstash request failed with status %d", resp.StatusCode))
	return &sandbox.Error{
		Op:        op,
		Kind:      kind,
		Outcome:   outcome,
		RequestID: resp.Header.Get("X-Request-ID"),
		Cause:     errors.New(message),
	}
}

func operationName(method, path string) string {
	return strings.ToLower(method) + " upstash " + strings.TrimPrefix(path, "/")
}

var _ sandbox.Provider = (*Client)(nil)

func consumeStream(body io.Reader, dst io.Writer) (*int, error) {
	const maxEventSize = 256 << 10
	var pending []byte
	buf := make([]byte, 32<<10)
	for {
		n, readErr := body.Read(buf)
		pending = append(pending, buf[:n]...)
		pos, marker := streamMarker(pending)
		end := pos
		if end < 0 {
			end = max(0, len(pending)-maxMarker+1)
		}
		if end > 0 {
			if err := execwire.Write(dst, pending[:end]); err != nil {
				return nil, streamFailure(err)
			}
			pending = pending[end:]
		}
		if pos >= 0 {
			if line, _, ok := bytes.Cut(pending[len(marker):], []byte("\n")); ok && len(line) <= maxEventSize {
				if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
					return decodeStreamEvent(marker, bytes.TrimSpace(data))
				}
			}
			if len(pending) > maxEventSize {
				return nil, streamFailure(errors.New("oversized Upstash command event"))
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			readErr = nil
			if len(pending) != 0 {
				readErr = execwire.Write(dst, pending)
			}
		}
		return nil, streamFailure(readErr)
	}
}

func decodeStreamEvent(marker string, data []byte) (*int, error) {
	if marker == errorMarker {
		return nil, &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrTemporary, Outcome: sandbox.Confirmed, Cause: errors.New(string(data))}
	}
	var exit struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal(data, &exit); err != nil || exit.ExitCode == nil {
		return nil, streamFailure(err)
	}
	return exit.ExitCode, nil
}

func streamFailure(cause error) error {
	return &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: cause}
}

func streamMarker(pending []byte) (int, string) {
	exit := bytes.Index(pending, []byte(exitMarker))
	err := bytes.Index(pending, []byte(errorMarker))
	if err >= 0 && (exit < 0 || err < exit) {
		return err, errorMarker
	}
	return exit, exitMarker
}
