// Package sprites implements sandbox.Provider and native Fly.io Sprite operations.
package sprites

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
	"github.com/kelindar/enclave/internal/httpwire"
)

const (
	provider       = "sprites"
	defaultBaseURL = "https://api.sprites.dev"
	defaultTimeout = 30 * time.Second
)

// Config holds credentials and transport settings. Most callers set Token alone.
type Config struct {
	// Token is the Fly.io Sprites API token. It can be empty when Authenticate
	// supplies the Authorization header.
	Token string

	// Endpoint is the API base URL without /v1. An empty value uses
	// https://api.sprites.dev. Plain HTTP is allowed for loopback hosts.
	Endpoint string

	// HTTPClient handles HTTP requests. Nil uses http.DefaultClient's settings
	// with a 30-second timeout if it has no timeout. New copies the client,
	// shares its transport and cookie jar, and disables redirects on the copy.
	HTTPClient *http.Client

	// Authenticate runs after the Token header is set, for both HTTP and
	// WebSocket requests. It may replace that header. The callback must be safe
	// for concurrent use if the client is shared.
	Authenticate func(*http.Request) error

	// WebSocketDialer handles streaming execution and terminal connections.
	// Nil uses a copy of websocket.DefaultDialer with a 30-second handshake
	// timeout. HTTPClient does not configure WebSocket connections.
	WebSocketDialer WebSocketDialer
}

// WebSocketDialer opens a WebSocket connection. New copies a supplied
// *websocket.Dialer and uses other implementations as provided.
type WebSocketDialer interface {
	DialContext(context.Context, string, http.Header) (*websocket.Conn, *http.Response, error)
}

// New validates local settings. Fly checks credentials on the first request.
func New(config Config) (*Client, error) {
	endpoint, err := httpwire.Endpoint(cmp.Or(strings.TrimSpace(config.Endpoint), defaultBaseURL), "configure Sprites client")
	if err != nil {
		return nil, err
	}
	clientCopy := httpwire.Client(config.HTTPClient, defaultTimeout)
	wsDialer := config.WebSocketDialer
	if wsDialer == nil {
		dialer := *websocket.DefaultDialer
		dialer.HandshakeTimeout = defaultTimeout
		wsDialer = &dialer
	} else if dialer, ok := wsDialer.(*websocket.Dialer); ok {
		dialerCopy := *dialer
		wsDialer = &dialerCopy
	}

	return &Client{
		token:    config.Token,
		endpoint: endpoint,
		http:     clientCopy,
		auth:     config.Authenticate,
		wsDialer: wsDialer,
	}, nil
}

// NewName returns a caller-persistable, never-reused candidate name. Callers
// should persist the returned value before passing it as CreateOptions.RequestID.
func NewName(prefix string) (string, error) {
	prefix = cmp.Or(strings.TrimSpace(prefix), "enclave")
	if !validName(prefix) {
		return "", httpwire.Invalid("generate Sprite name")
	}
	var random [8]byte
	rand.Read(random[:])
	return prefix + "-" + hex.EncodeToString(random[:]), nil
}

// Client implements sandbox.Provider and sandbox.Streamer.
type Client struct {
	token string

	endpoint string
	http     http.Client
	auth     func(*http.Request) error
	wsDialer WebSocketDialer
}

var _ sandbox.Provider = (*Client)(nil)
var _ sandbox.Streamer = (*Client)(nil)

// Create uses RequestID as the Sprite name. Persist a fresh name before each
// creation so ResolveName can reconcile an ambiguous response.
func (c *Client) Create(ctx context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	name := strings.TrimSpace(opts.RequestID)
	if !validName(name) {
		return sandbox.SandboxRef{}, httpwire.Invalid("create Sprite")
	}

	recovery := sandbox.SandboxRef{Provider: provider, Name: name}
	body := map[string]string{"name": name}
	resp, err := c.requestJSON(ctx, http.MethodPost, route{Path: "/v1/sprites"}, body, "encode Sprite create")
	var sprite spriteResource
	if err := decodeResponse(resp, err, &sprite, "decode Sprite create response"); err != nil {
		return recovery, err
	}
	if !validID(sprite.ID) || !validName(sprite.Name) {
		return recovery, &sandbox.Error{
			Op: "decode Sprite create response", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown,
			RequestID: responseRequestID(resp), Cause: fmt.Errorf("response omitted sprite id or name"),
		}
	}
	ref := sprite.ref()
	if ref.Name != name {
		return ref, &sandbox.Error{
			Op: "validate Sprite create response", Kind: sandbox.ErrConflict, Outcome: sandbox.Confirmed,
			RequestID: responseRequestID(resp), Cause: fmt.Errorf("requested name %q, provider returned %q", name, sprite.Name),
		}
	}
	return ref, nil
}

// Status performs a control-plane lookup and does not issue a wake request.
func (c *Client) Status(ctx context.Context, ref sandbox.SandboxRef) (sandbox.Status, error) {
	sprite, err := c.lookupRef(ctx, ref, "status Sprite")
	if err != nil {
		return sandbox.Status{}, err
	}
	return statusFor(sprite.Status), nil
}

// Delete checks the ID before issuing the name-routed delete. A replacement
// can race between lookup and deletion, so callers must avoid reusing names.
func (c *Client) Delete(ctx context.Context, ref sandbox.SandboxRef) error {
	target := c.verifyRoute(ctx, ref, route{}, "delete Sprite")
	resp, err := c.request(ctx, http.MethodDelete, target, "", nil)
	if err != nil {
		return httpwire.IgnoreNotFound(err)
	}
	return resp.Body.Close()
}

func (c *Client) Exec(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	return execwire.Collect(ctx, c, ref, cmd)
}

// ExecHTTPStream uses Fly's non-TTY HTTP stream. Its unescaped frame markers
// (0x01 stdout, 0x02 stderr, 0x03 exit) can be confused with output bytes.
// ExecStream uses WebSocket frame boundaries to preserve binary output.
func (c *Client) ExecHTTPStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	stdout, stderr = cmp.Or(stdout, io.Discard), cmp.Or(stderr, io.Discard)

	target := c.verifyRoute(ctx, ref, execRoute(ref, cmd, false, false), "exec Sprite")
	resp, err := c.request(ctx, http.MethodPost, target, "application/octet-stream", nil)
	if err != nil {
		return sandbox.Result{}, err
	}
	defer resp.Body.Close()

	result, err := decodeExec(resp.Body, stdout, stderr, resp.Header.Get("X-Exit-Code"))
	var apiErr *sandbox.Error
	if errors.As(err, &apiErr) {
		apiErr.RequestID = responseRequestID(resp)
	}
	return result, err
}

func execRoute(ref sandbox.SandboxRef, cmd sandbox.Command, tty, stdin bool) route {
	target := (route{Path: "/exec", Err: validateRef(ref)}).Check(sandbox.ValidateCommand(cmd))
	if target.Err == nil {
		target = target.WithQuery(execQuery(cmd, tty, stdin))
	}
	return target
}

func (c *Client) ReadFile(ctx context.Context, ref sandbox.SandboxRef, file string, dst io.Writer) error {
	const op = "read Sprite file"
	target := fileRoute(ref, file, "/fs/read", dst != nil, op)
	resp, err := c.request(ctx, http.MethodGet, c.verifyRoute(ctx, ref, target, op), "", nil)
	return httpwire.CopyReply(resp, err, dst, &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: responseRequestID(resp)})
}

func (c *Client) WriteFile(ctx context.Context, ref sandbox.SandboxRef, file string, src io.Reader) error {
	const op = "write Sprite file"
	target := fileRoute(ref, file, "/fs/write", src != nil, op)
	resp, err := c.request(ctx, http.MethodPut, c.verifyRoute(ctx, ref, target, op), "application/octet-stream", src)
	if err != nil {
		return err
	}
	// The response contains metadata, but callers only need the transfer result.
	// Drain it so the transport can reuse the connection; malformed metadata is
	// not treated as a write failure after the provider accepted the bytes.
	return drainSpritesResponse(resp, "complete Sprite file write")
}

func fileRoute(ref sandbox.SandboxRef, file, path string, hasIO bool, op string) route {
	return (route{Path: path, Err: validateRef(ref)}).RejectIf(!hasIO || !validPath(file), op, "").
		WithQuery(url.Values{"path": {file}})
}

// Checkpoint captures a filesystem state for rewinding an existing Sprite.
type Checkpoint struct {
	ID         string   `json:"id"`
	CreateTime string   `json:"create_time"`
	IsAuto     bool     `json:"is_auto"`
	Comment    string   `json:"comment"`
	Health     string   `json:"health"`
	History    []string `json:"history,omitempty"`
	SourceID   string   `json:"source_id,omitempty"`
}

type CheckpointListOptions struct {
	IncludeAuto      bool
	IncludeUnhealthy bool
	History          string
}

// ProgressEvent is one line from the checkpoint/restore NDJSON stream.
type ProgressEvent struct {
	Time  string `json:"time"`
	Type  string `json:"type"`
	Code  string `json:"code,omitempty"`
	Data  string `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

func (c *Client) ListCheckpoints(ctx context.Context, ref sandbox.SandboxRef, opts CheckpointListOptions) ([]Checkpoint, error) {
	q := url.Values{}
	httpwire.SetQueryFlag(q, "includeAuto", opts.IncludeAuto)
	httpwire.SetQueryFlag(q, "includeUnhealthy", opts.IncludeUnhealthy)
	httpwire.SetQueryValue(q, "history", opts.History)
	var checkpoints []Checkpoint
	if err := c.jsonCall(ctx, ref, http.MethodGet, route{Path: "/checkpoints" + httpwire.QuerySuffix(q)}, nil, "Sprite checkpoints", &checkpoints); err != nil {
		return nil, err
	}
	return checkpoints, nil
}

func (c *Client) GetCheckpoint(ctx context.Context, ref sandbox.SandboxRef, id string) (Checkpoint, error) {
	target := resourceRoute(ref, "/checkpoints/", id, "get Sprite checkpoint")
	return jsonValue[Checkpoint](ctx, c, ref, http.MethodGet, target, "Sprite checkpoint", nil)
}

func (c *Client) CreateCheckpoint(ctx context.Context, ref sandbox.SandboxRef, comment string) ([]ProgressEvent, error) {
	return c.progress(ctx, ref, route{Path: "/checkpoint"}, struct {
		Comment string `json:"comment,omitempty"`
	}{Comment: comment}, "create Sprite checkpoint")
}

func (c *Client) RestoreCheckpoint(ctx context.Context, ref sandbox.SandboxRef, id string) ([]ProgressEvent, error) {
	const op = "restore Sprite checkpoint"
	target := resourceRoute(ref, "/checkpoints/", id, op).Append("/restore")
	return c.progress(ctx, ref, target, nil, op)
}

// Session describes an active exec session that can be attached over WebSocket.
type Session struct {
	ID             string `json:"id"`
	Command        string `json:"command"`
	Created        string `json:"created"`
	IsActive       bool   `json:"is_active"`
	TTY            bool   `json:"tty"`
	Workdir        string `json:"workdir"`
	LastActivity   string `json:"last_activity"`
	BytesPerSecond int64  `json:"bytes_per_second"`
}

func (c *Client) ListSessions(ctx context.Context, ref sandbox.SandboxRef) ([]Session, error) {
	const op = "list Sprite sessions"
	target := c.verifyRoute(ctx, ref, route{Path: "/exec"}, op)
	var payload struct {
		Sessions []Session `json:"sessions"`
		Error    string    `json:"error"`
	}
	resp, err := c.request(ctx, http.MethodGet, target, "", nil)
	if err := decodeResponse(resp, err, &payload, "decode Sprite sessions"); err != nil {
		return nil, err
	}
	if payload.Error != "" {
		return nil, &sandbox.Error{Op: "list Sprite sessions", Kind: sandbox.ErrTemporary, Outcome: sandbox.Rejected, RequestID: responseRequestID(resp), Cause: fmt.Errorf("%s", payload.Error)}
	}
	return payload.Sessions, nil
}

func (c *Client) KillSession(ctx context.Context, ref sandbox.SandboxRef, id, signal string) ([]ProgressEvent, error) {
	const op = "kill Sprite session"
	target := resourceRoute(ref, "/exec/", id, op).Append("/kill")
	q := url.Values{}
	httpwire.SetQueryValue(q, "signal", signal)
	return c.progress(ctx, ref, target.WithQuery(q), nil, op)
}

func resourceRoute(ref sandbox.SandboxRef, collection, id, op string) route {
	return (route{Path: collection, Err: validateRef(ref)}).
		RejectIf(!validID(id), op, "").Append(url.PathEscape(id))
}

func (c *Client) progress(ctx context.Context, ref sandbox.SandboxRef, target route, body any, op string) ([]ProgressEvent, error) {
	resp, err := c.requestJSON(ctx, http.MethodPost, c.verifyRoute(ctx, ref, target, op), body, "encode "+op)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readProgress(resp)
}

func validateRef(ref sandbox.SandboxRef) error {
	if err := sandbox.ValidateRef(ref, provider); err != nil {
		return err
	}
	if !validName(ref.Name) {
		return httpwire.Invalid("route Sprite")
	}
	return nil
}

func (c *Client) lookupRef(ctx context.Context, ref sandbox.SandboxRef, op string) (spriteResource, error) {
	if err := validateRef(ref); err != nil {
		return spriteResource{}, err
	}
	sprite, _, err := c.lookup(ctx, ref.Name)
	if err == nil && sprite.ID != ref.ID {
		return spriteResource{}, &sandbox.Error{Op: op, Kind: sandbox.ErrStale, Outcome: sandbox.Rejected, Cause: fmt.Errorf("provider id %q does not match reference %q", sprite.ID, ref.ID)}
	}
	return sprite, err
}

func (c *Client) lookup(ctx context.Context, name string) (spriteResource, string, error) {
	var sprite spriteResource
	resp, err := c.request(ctx, http.MethodGet, route{Path: spritePath(name)}, "", nil)
	err = decodeResponse(resp, err, &sprite, "decode Sprite resource")
	return sprite, responseRequestID(resp), err
}

type spriteResource struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	URL         string       `json:"url"`
	URLSettings *URLSettings `json:"url_settings"`
}

func (resource spriteResource) ref() sandbox.SandboxRef {
	return sandbox.SandboxRef{Provider: provider, ID: resource.ID, Name: resource.Name}
}

func (c *Client) requestJSON(ctx context.Context, method string, target route, body any, encodeOp string) (*http.Response, error) {
	reader, err := target.EncodeJSON(body, encodeOp)
	return c.request(ctx, method, target.Check(err), httpwire.JSONContentType(reader), reader)
}

func (c *Client) request(ctx context.Context, method string, target route, contentType string, body io.Reader) (*http.Response, error) {
	return c.send(ctx, &c.http, method, target, contentType, body, method+" Sprite")
}

func (c *Client) send(ctx context.Context, client *http.Client, method string, target route, contentType string, body io.Reader, op string) (*http.Response, error) {
	target.Path = c.endpoint + target.Path
	return httpwire.Send(ctx, client, method, target, body, httpwire.RequestHeaders{ContentType: contentType, BearerToken: c.token, Authenticate: c.auth}, httpwire.ResponsePolicy{
		Operation: op, TransportOperation: op + " (no HTTP response)", ReadFailureOutcome: sandbox.Rejected,
		Rejection: func(req *http.Request, resp *http.Response) error {
			return responseError(op, resp, req.Method != http.MethodGet)
		},
	})
}

func responseError(op string, resp *http.Response, mutation bool) error {
	var payload struct {
		Error     json.RawMessage `json:"error"`
		Message   string          `json:"message"`
		Detail    string          `json:"detail"`
		RequestID string          `json:"request_id"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(body, &payload)
	status := strings.TrimSpace(fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
	failure := &sandbox.Error{Op: op + " (HTTP " + status + ")", Kind: httpwire.StatusKind(resp.StatusCode, sandbox.ErrTemporary), Outcome: sandbox.Rejected, RequestID: responseRequestID(resp)}
	var nested struct {
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(payload.Error, &nested)
	failure.RequestID = cmp.Or(failure.RequestID, payload.RequestID, nested.RequestID)
	if mutation && resp.StatusCode >= 500 {
		failure.Outcome = sandbox.Unknown
	}
	switch resp.StatusCode {
	case http.StatusUnprocessableEntity:
		failure.Kind = sandbox.ErrInvalid
	case http.StatusPaymentRequired:
		failure.Kind = sandbox.ErrState
	case http.StatusNotImplemented:
		failure.Kind = sandbox.ErrUnsupported
	}
	if failure.Kind != sandbox.ErrTemporary {
		failure.Outcome = sandbox.Rejected
	}
	var flat string
	_ = json.Unmarshal(payload.Error, &flat)
	if message := cmp.Or(payload.Message, payload.Detail, nested.Message, flat); message != "" {
		failure.Cause = fmt.Errorf("provider error: %s", message)
	}
	return failure
}

func decodeResponse(resp *http.Response, err error, dst any, op string) error {
	failure := sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: responseRequestID(resp)}
	return httpwire.DecodeJSONReply(resp, err, dst, failure, httpwire.JSONReplyOptions{Limit: new(int64(1 << 20))})
}

func decodeExec(body io.Reader, stdout, stderr io.Writer, headerExit string) (sandbox.Result, error) {
	// Unframed output before the first tag belongs to stdout.
	output := stdout
	reader := bufio.NewReaderSize(body, 32<<10)
	var payload [1]byte
	for {
		b, err := reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				if code, parseErr := strconv.Atoi(headerExit); parseErr == nil {
					return sandbox.Result{ExitCode: &code}, nil
				}
				err = io.ErrUnexpectedEOF
			}
			return sandbox.Result{}, terminalWireError("read Sprite command output", err)
		}
		switch b {
		case 1:
			output = stdout
		case 2:
			output = stderr
		case 3:
			value, err := reader.ReadByte()
			// The provider can end a successful stream with only the exit tag.
			if err != nil && err != io.EOF {
				return sandbox.Result{}, terminalWireError("read Sprite command output", err)
			}
			return sandbox.Result{ExitCode: new(int(value))}, nil
		default:
			payload[0] = b
			if err := execwire.Write(output, payload[:]); err != nil {
				return sandbox.Result{}, terminalWireError("write Sprite command output", err)
			}
		}
	}
}

func readProgress(resp *http.Response) ([]ProgressEvent, error) {
	var events []ProgressEvent
	read := execwire.NDJSON(io.LimitReader(resp.Body, 8<<20), 1<<20)
	complete := false
	for {
		var event ProgressEvent
		err := read(&event)
		if err == io.EOF && complete {
			return events, nil
		}
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return events, &sandbox.Error{Op: "read Sprite progress", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: responseRequestID(resp), Cause: err}
		}
		events = append(events, event)
		if event.Type == "error" {
			return events, &sandbox.Error{Op: "complete Sprite checkpoint operation", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, RequestID: responseRequestID(resp), Cause: errors.New(event.Error)}
		}
		complete = complete || event.Type == "complete"
	}
}

func responseRequestID(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	return cmp.Or(resp.Header.Get("X-Request-ID"), resp.Header.Get("Fly-Request-ID"))
}

func spritePath(name string) string { return "/v1/sprites/" + url.PathEscape(name) }

func validID(id string) bool {
	return strings.TrimSpace(id) != "" && httpwire.ValidSegment(id)
}

func validName(name string) bool {
	return validID(name) && !strings.ContainsAny(name, " \t\r\n")
}

func validPath(path string) bool {
	return strings.TrimSpace(path) != "" && !strings.ContainsRune(path, 0)
}

func execQuery(cmd sandbox.Command, tty, stdin bool) url.Values {
	query := url.Values{"cmd": cmd.Argv, "path": {cmd.Argv[0]}, "stdin": {strconv.FormatBool(stdin)}}
	httpwire.SetQueryFlag(query, "tty", tty)
	httpwire.SetQueryValue(query, "dir", cmd.Dir)
	for _, key := range slices.Sorted(maps.Keys(cmd.Env)) {
		query.Add("env", key+"="+cmd.Env[key])
	}
	return query
}

var spriteStates = map[string]sandbox.State{
	"running":   sandbox.Running,
	"warm":      sandbox.Paused,
	"suspended": sandbox.Paused,
	"cold":      sandbox.Stopped,
	"deleting":  sandbox.Pending,
	"error":     sandbox.Failed,
}

func statusFor(native string) sandbox.Status {
	return sandbox.Status{Native: native, State: cmp.Or(spriteStates[strings.ToLower(native)], sandbox.UnknownState)}
}
