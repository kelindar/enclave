package munito

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

const (
	// GPUTypeL4 is the only GPU type currently documented by Munito.
	GPUTypeL4 = "L4"
)

// GPUOptions requests one to eight whole NVIDIA L4 GPUs for a sandbox.
type GPUOptions struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

// Validate checks the documented GPU request before any HTTP request is sent.
func (o GPUOptions) Validate() error {
	if strings.TrimSpace(o.Type) == "" {
		return invalid("validate Munito GPU request", "GPU type is required")
	}
	if o.Type != GPUTypeL4 {
		return unsupported("create Munito GPU sandbox", "GPU type "+o.Type+" is not supported")
	}
	if o.Count < 1 || o.Count > 8 {
		return invalid("validate Munito GPU request", "GPU count must be between 1 and 8")
	}
	return nil
}

func validateGPUCreate(o CreateOptions) error {
	if o.GPU == nil {
		return nil
	}
	if err := o.GPU.Validate(); err != nil {
		return err
	}
	const op = "create Munito GPU sandbox"
	switch {
	case o.Template != "" && o.Template != "base":
		return unsupported(op, "custom or non-base templates are unavailable for GPU sandboxes")
	case o.Internet != nil && *o.Internet:
		return unsupported(op, "outbound internet is unavailable for GPU sandboxes")
	case o.Persistent != nil && *o.Persistent:
		return unsupported(op, "persistent GPU sandboxes are unavailable")
	case len(o.Networks) != 0:
		return unsupported(op, "private networks are unavailable for GPU sandboxes")
	default:
		return nil
	}
}

// SandboxInfo is Munito's provider-native sandbox representation; stopped sandbox timestamps may be null.
type SandboxInfo struct {
	ID          string            `json:"id"`
	Object      string            `json:"object,omitempty"`
	Status      string            `json:"status"`
	Template    string            `json:"template,omitempty"`
	Size        string            `json:"size,omitempty"`
	VCPUs       int               `json:"vcpus,omitempty"`
	MemoryMiB   int               `json:"memory_mib,omitempty"`
	DiskGiB     int               `json:"disk_gib,omitempty"`
	GPU         *GPUOptions       `json:"gpu,omitempty"`
	Reserved    bool              `json:"reserved,omitempty"`
	Internet    bool              `json:"internet,omitempty"`
	Persistent  bool              `json:"persistent,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	CreatedAt   *int64            `json:"created_at,omitempty"`
	StartedAt   *int64            `json:"started_at,omitempty"`
	ExpiresAt   *int64            `json:"expires_at,omitempty"`
	EndedAt     *int64            `json:"ended_at,omitempty"`
	EndReason   string            `json:"end_reason,omitempty"`
	PublicPorts []int             `json:"public_ports,omitempty"`
	SSHKeys     []string          `json:"ssh_keys,omitempty"`
	Hostname    string            `json:"hostname,omitempty"`
	Networks    []NetworkMember   `json:"networks,omitempty"`
	Command     *StartupResult    `json:"command,omitempty"`
}

// StartupResult is the result of an optional command submitted during create.
type StartupResult struct {
	ExitCode   *int   `json:"exit_code,omitempty"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// SandboxListOptions controls Munito's cursor-based listing; metadata uses ANDed key=value filters.
type SandboxListOptions struct {
	Status   string
	Limit    int
	After    string
	Metadata []string
}

// SandboxPage is one GET /sandboxes page; callers persist LastID for the next After value.
type SandboxPage struct {
	Object  string        `json:"object,omitempty"`
	Data    []SandboxInfo `json:"data"`
	FirstID string        `json:"first_id,omitempty"`
	LastID  string        `json:"last_id,omitempty"`
	HasMore bool          `json:"has_more,omitempty"`
}

// ListSandboxes lists newest sandboxes first and accepts at most one options value.
func (c *Client) ListSandboxes(ctx context.Context, options ...SandboxListOptions) (SandboxPage, error) {
	if len(options) > 1 {
		return SandboxPage{}, invalid("list Munito sandboxes", "at most one options value is allowed")
	}
	var opts SandboxListOptions
	if len(options) == 1 {
		opts = options[0]
	}
	values, validation := opts.query()
	target := (route{Path: "/sandboxes", Err: validation}).WithQuery(values)
	raw, err := jsonGet[json.RawMessage](ctx, c, target)
	if err != nil {
		return SandboxPage{}, err
	}
	page, err := decodeSandboxPage(raw)
	if err != nil {
		return SandboxPage{}, &sandbox.Error{Op: "decode Munito sandbox list", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: err}
	}
	return page, nil
}

// GetSandbox retrieves a provider-native record without creating, waking, or restoring it.
func (c *Client) GetSandbox(ctx context.Context, ref sandbox.SandboxRef) (SandboxInfo, error) {
	return jsonGet[SandboxInfo](ctx, c, sandboxRoute(ref))
}

func (o SandboxListOptions) query() (url.Values, error) {
	values := url.Values{}
	if o.Status != "" {
		status := strings.ToLower(strings.TrimSpace(o.Status))
		if httpwire.NormalizeState(sandbox.State(status)) == sandbox.UnknownState {
			return nil, invalid("list Munito sandboxes", "status is not a documented sandbox state")
		}
		values.Set("status", status)
	}
	if o.Limit < 0 || o.Limit > 100 {
		return nil, invalid("list Munito sandboxes", "limit must be between 1 and 100")
	}
	if o.Limit != 0 {
		values.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.After != "" {
		if strings.ContainsRune(o.After, 0) {
			return nil, invalid("list Munito sandboxes", "after contains a NUL")
		}
		values.Set("after", o.After)
	}
	for _, pair := range o.Metadata {
		index := strings.IndexByte(pair, '=')
		if index <= 0 || index == len(pair)-1 || strings.ContainsRune(pair, 0) {
			return nil, invalid("list Munito sandboxes", "metadata filters must use key=value")
		}
		values.Add("metadata", pair)
	}
	return values, nil
}

func decodeSandboxPage(raw json.RawMessage) (SandboxPage, error) {
	var page SandboxPage
	if err := json.Unmarshal(raw, &page); err == nil && (page.Data != nil || len(raw) != 0 && raw[0] == '{') {
		return page, nil
	}
	var records []SandboxInfo
	if err := json.Unmarshal(raw, &records); err != nil {
		return SandboxPage{}, err
	}
	return SandboxPage{Data: records}, nil
}

// Network is a provider-native private network and its current members.
type Network struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Members []NetworkMember `json:"members,omitempty"`
}

// NetworkMember describes a sandbox's network name and private IPv6 address.
type NetworkMember struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	DNSName string `json:"dns_name,omitempty"`
	Address string `json:"address,omitempty"`
}

// CreateNetwork creates a private network in the configured Munito workspace.
func (c *Client) CreateNetwork(ctx context.Context, name string) (Network, error) {
	target := route{Path: "/networks", Err: validateDNSLabel("create Munito network", name)}
	return jsonCall[Network](ctx, c, http.MethodPost, target, "encode Munito network", map[string]string{"name": name})
}

// ListNetworks lists all private networks and their current members.
func (c *Client) ListNetworks(ctx context.Context) ([]Network, error) {
	return list[Network](ctx, c, route{Path: "/networks"}, "decode Munito network list", "data", "networks", "items")
}

// GetNetwork retrieves one network and its current members.
func (c *Client) GetNetwork(ctx context.Context, id string) (Network, error) {
	return jsonGet[Network](ctx, c, route{}.Child("/networks/", id, "get Munito network"))
}

// DeleteNetwork deletes a network that has no running members.
func (c *Client) DeleteNetwork(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodDelete, route{}.Child("/networks/", id, "delete Munito network"), nil)
}

// JoinNetwork adds a running sandbox to a private network and returns its resulting record.
func (c *Client) JoinNetwork(ctx context.Context, ref sandbox.SandboxRef, networkID string) (SandboxInfo, error) {
	return c.changeNetwork(ctx, http.MethodPost, ref, networkID, "join Munito network")
}

// LeaveNetwork removes a sandbox from a private network and returns its resulting record.
func (c *Client) LeaveNetwork(ctx context.Context, ref sandbox.SandboxRef, networkID string) (SandboxInfo, error) {
	return c.changeNetwork(ctx, http.MethodDelete, ref, networkID, "leave Munito network")
}

func (c *Client) changeNetwork(ctx context.Context, method string, ref sandbox.SandboxRef, networkID, op string) (SandboxInfo, error) {
	target := sandboxRoute(ref).Child("/networks/", networkID, op)
	var result SandboxInfo
	if err := c.doJSON(ctx, method, target, &result); err != nil {
		return SandboxInfo{}, err
	}
	return result, nil
}

// Template is a custom container-image template and its newest build state.
type Template struct {
	ID        string         `json:"id"`
	Object    string         `json:"object,omitempty"`
	Name      string         `json:"name"`
	Status    string         `json:"status"`
	Version   int            `json:"version,omitempty"`
	Image     string         `json:"image,omitempty"`
	Digest    string         `json:"digest,omitempty"`
	SizeBytes int64          `json:"size_bytes,omitempty"`
	Build     *TemplateBuild `json:"build,omitempty"`
	CreatedAt *int64         `json:"created_at,omitempty"`
	UpdatedAt *int64         `json:"updated_at,omitempty"`
}

// TemplateBuild is the newest image build associated with a template.
type TemplateBuild struct {
	Version   int                 `json:"version,omitempty"`
	Image     string              `json:"image,omitempty"`
	Status    string              `json:"status,omitempty"`
	Digest    string              `json:"digest,omitempty"`
	Error     *TemplateBuildError `json:"error,omitempty"`
	Log       string              `json:"log,omitempty"`
	StartedAt *int64              `json:"started_at,omitempty"`
	EndedAt   *int64              `json:"ended_at,omitempty"`
}

// TemplateBuildError is returned when the newest template build fails.
type TemplateBuildError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// RegistryAuth is used while Munito builds a private registry image and is not retained.
type RegistryAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// TemplateOptions describes a custom template deployment.
type TemplateOptions struct {
	Name         string        `json:"name"`
	Image        string        `json:"image"`
	RegistryAuth *RegistryAuth `json:"registry_auth,omitempty"`
}

// CreateTemplateOptions aliases TemplateOptions for callers that prefer create terminology.
type CreateTemplateOptions = TemplateOptions

// DeployTemplate starts an image build; inspect Template.Build or GetTemplate for completion.
func (c *Client) DeployTemplate(ctx context.Context, opts TemplateOptions) (Template, error) {
	const op = "deploy Munito template"
	target := route{Path: "/templates", Err: validateDNSLabel(op, opts.Name)}
	switch opts.Name {
	case "base", "ubuntu", "agent", "desktop":
		target = target.RejectIf(true, op, "built-in template names cannot be deployed")
	}
	target = target.RejectIf(strings.TrimSpace(opts.Image) == "" || strings.ContainsRune(opts.Image, 0), op, "image is required")
	auth := opts.RegistryAuth
	target = target.RejectIf(auth != nil && (strings.TrimSpace(auth.Username) == "" || auth.Password == ""), op, "registry credentials require username and password")
	return jsonCall[Template](ctx, c, http.MethodPost, target, "encode Munito template", opts)
}

// CreateTemplate is a naming-compatible wrapper around DeployTemplate.
func (c *Client) CreateTemplate(ctx context.Context, opts CreateTemplateOptions) (Template, error) {
	return c.DeployTemplate(ctx, opts)
}

// ListTemplates lists custom templates in the configured workspace.
func (c *Client) ListTemplates(ctx context.Context) ([]Template, error) {
	return list[Template](ctx, c, route{Path: "/templates"}, "decode Munito template list", "data", "templates", "items")
}

// GetTemplate retrieves a template by its name or provider-assigned id.
func (c *Client) GetTemplate(ctx context.Context, nameOrID string) (Template, error) {
	return jsonGet[Template](ctx, c, route{}.Child("/templates/", nameOrID, "get Munito template"))
}

// DeleteTemplate deletes a template and its versions; existing sandboxes continue running.
func (c *Client) DeleteTemplate(ctx context.Context, nameOrID string) error {
	return c.doJSON(ctx, http.MethodDelete, route{}.Child("/templates/", nameOrID, "delete Munito template"), nil)
}

func decodeList[T any](raw json.RawMessage, keys ...string) ([]T, error) {
	var items []T
	arrayErr := json.Unmarshal(raw, &items)
	if arrayErr == nil {
		return items, nil
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	for _, key := range keys {
		value, ok := envelope[key]
		if !ok || string(value) == "null" {
			continue
		}
		if err := json.Unmarshal(value, &items); err != nil {
			return nil, err
		}
		return items, nil
	}
	return nil, arrayErr
}

func validateDNSLabel(op, value string) error {
	if value == "" || len(value) > 63 || value[0] == '-' || value[len(value)-1] == '-' {
		return invalid(op, "name must be a DNS label of 1 to 63 characters")
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return invalid(op, "name must use lowercase letters, digits, and hyphens")
		}
	}
	return nil
}

func unsupported(op, message string) error {
	return &sandbox.Error{Op: op, Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched, Cause: errors.New(message)}
}

// ResolveRequest recovers an ambiguous create without retrying beyond the idempotency window.
func (c *Client) ResolveRequest(ctx context.Context, id string) (sandbox.SandboxRef, error) {
	const label = "enclave_request_id"
	page, err := c.ListSandboxes(ctx, SandboxListOptions{Metadata: []string{label + "=" + id}, Limit: 2})
	if err != nil {
		return sandbox.SandboxRef{}, err
	}
	if len(page.Data) != 1 || page.HasMore || page.Data[0].Metadata[label] != id {
		return sandbox.SandboxRef{}, sandbox.ErrUnknown
	}
	return sandboxRef(page.Data[0].ID), nil
}

// CreateAgent provisions the persistent, networked template used by the qualification runner.
func (c *Client) CreateAgent(ctx context.Context, id string) (sandbox.SandboxRef, error) {
	return c.CreateWithOptions(ctx, CreateOptions{RequestID: id, Template: "agent", Metadata: map[string]string{"enclave_request_id": id}, Persistent: new(true), Internet: new(true)})
}
