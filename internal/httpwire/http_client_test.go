package httpwire

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const retryAfterHeader = "Retry-After"

func TestCredentialHeader(t *testing.T) {
	for _, tc := range []struct{ header, token, name, value string }{
		{"", "key", "Authorization", "Bearer key"},
		{"authorization", "Bearer key", "Authorization", "Bearer key"},
		{"x-api-key", "key", "X-Api-Key", "key"},
		{"", "", "Authorization", ""},
	} {
		name, value := CredentialHeader(tc.header, tc.token)
		assert.Equal(t, tc.name, name)
		assert.Equal(t, tc.value, value)
	}
}

func TestRejectedRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Request(ctx, "GET", "/", "read", nil, RequestHeaders{})
	assert.ErrorIs(t, err, context.Canceled)
	_, err = Send(t.Context(), nil, "bad method", Route{Path: "/"}, nil, RequestHeaders{}, ResponsePolicy{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = JSONBody(make(chan int), "write")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	err = Authenticate(nil, func(*http.Request) error { return io.ErrClosedPipe }, "auth")
	assert.ErrorIs(t, err, sandbox.ErrAuth)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	assert.ErrorIs(t, rejectRedirect(nil, nil), http.ErrUseLastResponse)
	assert.ErrorIs(t, StatusKind(400, nil), sandbox.ErrInvalid)
	assert.Equal(t, sandbox.UnknownState, NormalizeState("other"))
	for _, failure := range []*sandbox.Error{nil, {Op: "read", Kind: sandbox.ErrTemporary}} {
		resp := &http.Response{Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}
		err = CopyReply(resp, nil, io.Discard, failure)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	}
}

func TestHandshake(t *testing.T) {
	for status, want := range map[int]error{401: sandbox.ErrAuth, 403: sandbox.ErrAuth, 404: sandbox.ErrNotFound, 500: sandbox.ErrTemporary} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			resp := &http.Response{StatusCode: status, Header: make(http.Header)}
			resp.Header.Set("X-Request-ID", "job")
			if status != 500 {
				resp.Body = http.NoBody
			}
			err := HandshakeError(resp, "connect", sandbox.NotDispatched, io.ErrClosedPipe)
			require.ErrorIs(t, err, want)
			assert.Equal(t, "job", err.RequestID)
		})
	}
}

func TestEndpoint(t *testing.T) {
	for _, raw := range []string{"%", "/path", "https://user@a", "https://a?q", "https://a#f", "ftp://localhost", "http://host"} {
		_, err := Endpoint(raw, "check")
		require.ErrorIs(t, err, sandbox.ErrInvalid, raw)
	}
	for _, raw := range []string{"http://localhost", "http://127.0.0.1", "https://a"} {
		got, err := Endpoint(raw+"/", "check")
		require.NoError(t, err)
		require.Equal(t, raw, got)
	}
}

func TestResponsePolicy(t *testing.T) {
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Timeout: 5}
	require.Equal(t, http.DefaultClient.Timeout, Client(nil, 10).Timeout)
	client := &http.Client{Transport: RoundTripper(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodHead, r.Method)
		return &http.Response{StatusCode: 103, Body: http.NoBody}, nil
	})}
	reject := func(*http.Request, *http.Response) error { return io.ErrUnexpectedEOF }
	_, err := Send(t.Context(), client, http.MethodHead, Route{Path: "https://example.org"}, nil, RequestHeaders{}, ResponsePolicy{Rejection: reject})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	for _, tc := range []struct {
		status    int
		allow, ok bool
	}{
		{204, true, true}, {204, false, false}, {200, true, false},
	} {
		resp := &http.Response{StatusCode: tc.status, Body: http.NoBody}
		err := DecodeJSONReply(resp, nil, new(string), sandbox.Error{Kind: sandbox.ErrInvalid}, JSONReplyOptions{AllowNoContent: tc.allow})
		require.Equal(t, tc.ok, err == nil)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2027, time.January, 2, 12, 0, 0, 0, time.UTC)
	date := now.Add(2 * time.Minute)
	for header, want := range map[string]*time.Time{
		"3":                              new(now.Add(3 * time.Second)),
		"0":                              &now,
		date.Format(http.TimeFormat):     &date,
		"tomorrow":                       nil,
		"9223372037":                     nil, // Overflows time.Duration.
		"999999999999999999999999999999": nil,
	} {
		assert.Equal(t, want, RetryAfter(http.Header{retryAfterHeader: {header}}, now), header)
	}
}

func TestRetryHeader(t *testing.T) {
	original := &sandbox.Error{Kind: sandbox.ErrRateLimit}
	now := time.Now().UTC()
	client := &http.Client{Transport: RoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{retryAfterHeader: {"1"}},
			Body:       http.NoBody,
		}, nil
	})}
	_, err := Send(t.Context(), client, http.MethodPost, Route{Path: "https://example.org"}, nil, RequestHeaders{}, ResponsePolicy{
		Operation: "request",
		Rejection: func(*http.Request, *http.Response) error {
			return original
		},
	})
	var failure *sandbox.Error
	require.ErrorAs(t, err, &failure)
	require.NotNil(t, failure.RetryAfter)
	assert.WithinDuration(t, now.Add(time.Second), *failure.RetryAfter, time.Second)
	assert.Nil(t, original.RetryAfter)
	assert.ErrorIs(t, err, sandbox.ErrRateLimit)
}

func TestRetryHeaderPropagation(t *testing.T) {
	t.Run("decode", func(t *testing.T) {
		now := time.Now().UTC()
		resp := &http.Response{
			Header: http.Header{retryAfterHeader: {"2"}},
			Body:   io.NopCloser(strings.NewReader("{")),
		}
		err := DecodeJSONReply(resp, nil, new(string), sandbox.Error{Kind: sandbox.ErrTemporary}, JSONReplyOptions{})
		var failure *sandbox.Error
		require.ErrorAs(t, err, &failure)
		require.NotNil(t, failure.RetryAfter)
		assert.WithinDuration(t, now.Add(2*time.Second), *failure.RetryAfter, 2*time.Second)
	})

	t.Run("handshake", func(t *testing.T) {
		now := time.Now().UTC()
		resp := &http.Response{Header: http.Header{retryAfterHeader: {"3"}}, Body: http.NoBody}
		failure := HandshakeError(resp, "connect", sandbox.NotDispatched, io.ErrClosedPipe)
		require.NotNil(t, failure.RetryAfter)
		assert.WithinDuration(t, now.Add(3*time.Second), *failure.RetryAfter, 2*time.Second)
	})
}
