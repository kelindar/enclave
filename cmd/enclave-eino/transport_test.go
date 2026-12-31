package main

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/httpwire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpoint(t *testing.T) {
	const host = "allowed.example"
	const scheme = "https"
	const allowedURL = scheme + "://" + host + "/resource"

	for _, tc := range []struct {
		name, requestURL, scheme, host string
		status                         int
		wantHeader                     string
		wantAuth                       bool
	}{
		{name: "redirect host", requestURL: "https://other.example/resource", scheme: scheme, host: host},
		{name: "redirect scheme", requestURL: "http://allowed.example/resource", scheme: scheme, host: host},
		{name: "authorization failure", requestURL: allowedURL, scheme: scheme, host: host, status: http.StatusUnauthorized, wantAuth: true},
		{name: "forbidden", requestURL: allowedURL, scheme: scheme, host: host, status: http.StatusForbidden, wantAuth: true},
		{name: "network error", requestURL: allowedURL, scheme: scheme, host: host, status: -1},
		{name: "header", requestURL: allowedURL, host: host, wantHeader: "Bearer secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			transport := endpointTransport{scheme: tc.scheme, host: tc.host, headers: map[string]string{"Authorization": "Bearer secret"}, base: httpwire.RoundTripper(func(request *http.Request) (*http.Response, error) {
				called = true
				if tc.status < 0 {
					return nil, io.ErrUnexpectedEOF
				}
				if tc.status != 0 {
					return &http.Response{StatusCode: tc.status}, nil
				}
				assert.Equal(t, tc.wantHeader, request.Header.Get("Authorization"))
				return &http.Response{StatusCode: http.StatusOK}, nil
			})}
			request, err := http.NewRequest(http.MethodGet, tc.requestURL, nil)
			require.NoError(t, err)
			_, err = transport.RoundTrip(request)
			switch {
			case tc.status < 0:
				assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
			case tc.wantAuth:
				var failure *acp.RequestError
				require.ErrorAs(t, err, &failure)
				assert.Equal(t, -32000, failure.Code)
			case tc.wantHeader == "":
				require.Error(t, err)
				assert.False(t, called)
			default:
				require.NoError(t, err)
			}
		})
	}
}

func TestEndpointClient(t *testing.T) {
	const badEndpoint = "invalid MCP endpoint"
	const base = "https://chat.example/v1"
	for name, tc := range map[string]struct {
		url    string
		header string
		want   string
	}{
		"invalid url":  {"%", "", badEndpoint},
		"scheme":       {"ftp://chat.example", "", badEndpoint},
		"missing host": {"https:///v1", "", badEndpoint},
		"user":         {"https://user@chat.example", "", badEndpoint},
		"fragment":     {base + "#model", "", badEndpoint},
		"reserved":     {base, "x-enclave-turn-id", "reserved turn header"},
		"secure":       {url: base},
		"loopback":     {url: "http://localhost"},
	} {
		t.Run(name, func(t *testing.T) {
			var headers []acp.HttpHeader
			if tc.header != "" {
				headers = []acp.HttpHeader{{Name: tc.header}}
			}
			client, err := endpointClient(tc.url, headers)
			if tc.want != "" {
				assert.ErrorContains(t, err, tc.want)
				assert.Nil(t, client)
				return
			}
			require.NoError(t, err)
			assert.ErrorIs(t, client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
		})
	}
}

type rejectedBody struct {
	io.Reader
	closed bool
}

func (b *rejectedBody) Close() error {
	b.closed = true
	return io.ErrUnexpectedEOF
}

func TestRejectedResponse(t *testing.T) {
	body := &rejectedBody{}
	transport := endpointTransport{host: "host", base: httpwire.RoundTripper(func(r *http.Request) (*http.Response, error) {
		assert.Nil(t, r.Header.Values(einowire.TurnHeader))
		return &http.Response{StatusCode: http.StatusForbidden, Body: body}, nil
	})}
	ctx, err := turnContext(t.Context(), acp.Meta{einowire.TurnKey: json.RawMessage(`""`)})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://host", nil)
	require.NoError(t, err)
	req.Header.Set(einowire.TurnHeader, "stale")
	_, err = transport.RoundTrip(req)
	assert.Equal(t, acp.NewAuthRequired(nil), err)
	assert.True(t, body.closed)
	assert.Equal(t, "stale", req.Header.Get(einowire.TurnHeader))
}
