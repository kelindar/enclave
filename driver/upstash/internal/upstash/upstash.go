// Package upstash implements the sandbox contract for Upstash Box.
package upstash

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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
)

// Defaults holds the settings shared by all Create calls on a client.
type Defaults struct {
	Runtime, Snapshot string
	NetworkPolicy     *NetworkPolicy
	AttachHeaders     map[string]map[string]string
}

type Config struct {
	Defaults
	APIKey          string
	BaseURL         string
	HTTPClient      *http.Client
	WebSocketDialer *websocket.Dialer

	PollInterval  time.Duration
	CreateTimeout time.Duration
	MaxFileBytes  int64
}
type Client struct {
	defaults      Defaults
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
		defaults:      cfg.Defaults,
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

type NetworkPolicy struct {
	Mode           string
	AllowedDomains []string
	AllowedCIDRs   []string
	DeniedCIDRs    []string
}

func (c *Client) Create(ctx context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	return c.CreateWithHeaders(ctx, opts, c.defaults.AttachHeaders)
}

// CreateWithHeaders overrides the configured headers for one box.
func (c *Client) CreateWithHeaders(ctx context.Context, opts sandbox.CreateOptions, headers map[string]map[string]string) (sandbox.SandboxRef, error) {
	opts.WarnIdleTimeout(ctx)
	_, id, err := opts.Select(Provider, sandbox.Template{})
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	req := CreateOptions{
		Name: opts.RequestID, Runtime: c.defaults.Runtime,
		NetworkPolicy: c.defaults.NetworkPolicy, AttachHeaders: headers,
	}
	if snapshot := cmp.Or(id, c.defaults.Snapshot); snapshot != "" {
		return c.CreateFromSnapshot(ctx, snapshot, req)
	}
	return c.CreateWithOptions(ctx, req)
}

func (c *Client) CreateWithOptions(ctx context.Context, opts CreateOptions) (sandbox.SandboxRef, error) {
	const op = "create upstash box"
	target := route{Path: "/v2/box"}.Check(validatePolicy(opts.NetworkPolicy)).Check(unsupportedIf(opts.RequestID != "", op))
	return c.createBox(ctx, target, opts, op, op)
}

// CreateFromSnapshot restores a new box from an existing snapshot.
func (c *Client) CreateFromSnapshot(ctx context.Context, snapshotID string, opts CreateOptions) (sandbox.SandboxRef, error) {
	const op = "restore upstash snapshot"
	target := route{Path: "/v2/box/from-snapshot"}.Check(validatePolicy(opts.NetworkPolicy)).
		RejectIf(strings.TrimSpace(snapshotID) == "" || strings.ContainsRune(snapshotID, 0) || !utf8.ValidString(snapshotID), op, "").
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
func unsupportedIf(unsupported bool, op string) error {
	if unsupported {
		return &sandbox.Error{Op: op, Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return nil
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
		if i := slices.IndexFunc(list, func(item Snapshot) bool { return item.ID == snapshot.ID }); i >= 0 {
			snapshot = list[i]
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
	switch {
	case data.ID == "":
		return ref, &sandbox.Error{Op: unknownOp, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	case data.Status == "error":
		return ref, &sandbox.Error{Op: stateOp, Kind: sandbox.ErrState, Outcome: sandbox.Confirmed}
	}
	return ref, nil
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
	return workspacePath(path), nil
}

func workspacePath(path string) string {
	if path == "" || strings.HasPrefix(path, "/") {
		return path
	}
	return workspaceRoot + "/" + path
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
