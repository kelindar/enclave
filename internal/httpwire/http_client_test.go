package httpwire

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/iotest"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
