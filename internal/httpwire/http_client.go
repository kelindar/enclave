// Package httpwire holds the transport rules shared by provider adapters.
package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Client copies the caller's client, sharing its transport and cookie jar.
func Client(configured *http.Client, defaultTimeout time.Duration) http.Client {
	client := *cmp.Or(configured, http.DefaultClient)
	if configured == nil && client.Timeout == 0 {
		client.Timeout = defaultTimeout
	}
	client.CheckRedirect = rejectRedirect
	return client
}

func rejectRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type RoundTripper func(*http.Request) (*http.Response, error)

func (f RoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type RequestHeaders struct {
	Values       http.Header
	ContentType  string
	BearerToken  string
	Authenticate func(*http.Request) error
}

func Request(ctx context.Context, method, target, op string, body io.Reader, headers RequestHeaders) (*http.Request, error) {
	if err := ctx.Err(); err != nil {
		return nil, &sandbox.Error{Op: op, Outcome: sandbox.NotDispatched, Cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched, Cause: err}
	}
	if headers.Values != nil {
		req.Header = headers.Values.Clone()
	}
	if headers.ContentType != "" {
		req.Header.Set("Content-Type", headers.ContentType)
	}
	if headers.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+headers.BearerToken)
	}
	return req, Authenticate(req, headers.Authenticate, op)
}

// JSONBody encodes an optional request body before any request is dispatched.
func JSONBody(value any, op string) (io.Reader, error) {
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched, Cause: err}
	}
	return bytes.NewReader(data), nil
}

// CredentialHeader formats gateway credentials consistently. An empty token removes the header.
func CredentialHeader(header, token string) (string, string) {
	header = http.CanonicalHeaderKey(strings.TrimSpace(header))
	if header == "" {
		header = "Authorization"
	}
	if header == "Authorization" && token != "" && !strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = "Bearer " + token
	}
	return header, token
}

func Authenticate(req *http.Request, apply func(*http.Request) error, op string) error {
	if apply != nil {
		if err := apply(req); err != nil {
			return &sandbox.Error{Op: op, Kind: sandbox.ErrAuth, Outcome: sandbox.NotDispatched, Cause: err}
		}
	}
	return nil
}

type ResponsePolicy struct {
	Operation          string
	TransportOperation string
	ReadFailureOutcome sandbox.Outcome
	Rejection          func(*http.Request, *http.Response) error
}

// Send owns rejected responses. On success the caller owns the body.
func Send(ctx context.Context, client *http.Client, method string, target Route, body io.Reader, headers RequestHeaders, policy ResponsePolicy) (*http.Response, error) {
	if target.Err != nil {
		return nil, target.Err
	}
	req, err := Request(ctx, method, target.Path, policy.Operation, body, headers)
	if err != nil {
		return nil, err
	}
	// A mutation must never be replayed after an ambiguous delivery failure.
	outcome := policy.ReadFailureOutcome
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		req.GetBody = nil
		outcome = sandbox.Unknown
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &sandbox.Error{Op: cmp.Or(policy.TransportOperation, policy.Operation), Kind: sandbox.ErrTemporary, Outcome: outcome, Cause: err}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	retry := RetryAfter(resp.Header, time.Now())
	failure := policy.Rejection(req, resp)
	if detail, ok := errors.AsType[*sandbox.Error](failure); ok && retry != nil {
		result := *detail
		result.RetryAfter = retry
		return nil, &result
	}
	return nil, failure
}

func JSONContentType(body io.Reader) string {
	if body == nil {
		return ""
	}
	return "application/json"
}

// CopyReply closes the response and classifies transfer failures separately
// from request failures.
func CopyReply(resp *http.Response, err error, dst io.Writer, failure *sandbox.Error) error {
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(dst, resp.Body)
	if err != nil && failure != nil {
		return replyFailure(resp, err, *failure)
	}
	return err
}

// CloseResponse returns a dispatch error or closes the successful response.
func CloseResponse(resp *http.Response, err error) error {
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// DiscardReply closes an acknowledged response and returns only dispatch errors.
func DiscardReply(resp *http.Response, err error) error {
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

type JSONReplyOptions struct {
	Limit          *int64
	AllowNoContent bool
	DrainUnused    bool
}

// DecodeJSONReply owns the response body and wraps decode errors with the
// provider's error classification.
func DecodeJSONReply(resp *http.Response, err error, dst any, failure sandbox.Error, options JSONReplyOptions) error {
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if dst == nil || options.AllowNoContent && resp.StatusCode == http.StatusNoContent {
		if options.DrainUnused {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
		return nil
	}
	var body io.Reader = resp.Body
	if options.Limit != nil {
		body = io.LimitReader(body, *options.Limit)
	}
	if err := json.NewDecoder(body).Decode(dst); err != nil {
		return replyFailure(resp, err, failure)
	}
	return nil
}

func replyFailure(resp *http.Response, cause error, failure sandbox.Error) error {
	failure.RequestID = cmp.Or(failure.RequestID, resp.Header.Get("X-Request-ID"))
	failure.RetryAfter = RetryAfter(resp.Header, time.Now())
	failure.Cause = cause
	return &failure
}

// RetryAfter parses the provider's retry hint as a delay or HTTP timestamp.
// Invalid and overflowing hints are ignored.
func RetryAfter(headers http.Header, now time.Time) *time.Time {
	value := strings.TrimSpace(headers.Get("Retry-After"))
	if value == "" {
		return nil
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds > uint64(math.MaxInt64)/uint64(time.Second) {
			return nil
		}
		at := now.Add(time.Duration(seconds) * time.Second)
		return &at
	}
	if at, err := http.ParseTime(value); err == nil {
		return &at
	}
	return nil
}

func ResponseOutcome(method string) sandbox.Outcome {
	if method != http.MethodGet {
		return sandbox.Unknown
	}
	return ""
}

// Invalid describes input rejected before dispatch.
func Invalid(op string) *sandbox.Error {
	return &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched}
}

// IgnoreNotFound makes a delete idempotent after its reference was validated.
func IgnoreNotFound(err error) error {
	if errors.Is(err, sandbox.ErrNotFound) {
		return nil
	}
	return err
}

// StatusKind classifies HTTP errors shared by provider control planes.
func StatusKind(status int, fallback error) error {
	switch status {
	case http.StatusBadRequest:
		return sandbox.ErrInvalid
	case http.StatusUnauthorized, http.StatusForbidden:
		return sandbox.ErrAuth
	case http.StatusNotFound:
		return sandbox.ErrNotFound
	case http.StatusConflict:
		return sandbox.ErrConflict
	case http.StatusTooManyRequests:
		return sandbox.ErrRateLimit
	default:
		return fallback
	}
}

// NormalizeState accepts shared lifecycle states and preserves an unknown fallback.
func NormalizeState(state sandbox.State) sandbox.State {
	switch state {
	case sandbox.Pending, sandbox.Running, sandbox.Stopped, sandbox.Paused, sandbox.Failed:
		return state
	default:
		return sandbox.UnknownState
	}
}

// ValidSegment rejects paths and dot segments where a resource ID is expected.
func ValidSegment(value string) bool {
	return value != "" && value != "." && value != ".." && !strings.ContainsAny(value, "/\\\x00")
}

// Endpoint validates a control-plane URL before credentials can be sent.
func Endpoint(raw, op string) (string, error) {
	u, err := url.Parse(raw)
	if err == nil && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		host := u.Hostname()
		if u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())) {
			return strings.TrimRight(u.String(), "/"), nil
		}
	}
	return "", &sandbox.Error{Op: op, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched, Cause: err}
}

// SetQueryValue leaves the provider's default in effect for an empty value.
func SetQueryValue(query url.Values, key, value string) {
	if value != "" {
		query.Set(key, value)
	}
}

func SetQueryFlag(query url.Values, key string, enabled bool) {
	if enabled {
		query.Set(key, "true")
	}
}

// QuerySuffix produces a query suffix for a path without an existing query.
func QuerySuffix(query url.Values) string {
	if encoded := query.Encode(); encoded != "" {
		return "?" + encoded
	}
	return ""
}

// WebSocketURL keeps the endpoint path and upgrades the HTTP scheme.
func WebSocketURL(endpoint string) string {
	return "ws" + strings.TrimPrefix(endpoint, "http")
}

func HandshakeError(resp *http.Response, op string, outcome sandbox.Outcome, cause error) *sandbox.Error {
	failure := &sandbox.Error{Op: op, Kind: sandbox.ErrTemporary, Outcome: outcome, Cause: cause}
	if resp != nil {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		failure.RequestID = resp.Header.Get("X-Request-ID")
		failure.RetryAfter = RetryAfter(resp.Header, time.Now())
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			failure.Kind = sandbox.ErrAuth
		case http.StatusNotFound:
			failure.Kind = sandbox.ErrNotFound
		}
	}
	return failure
}
