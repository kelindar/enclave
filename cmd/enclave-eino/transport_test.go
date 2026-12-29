package main

import (
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/httpwire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
)

func TestEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, requestURL, scheme, host string
		status                         int
		wantHeader                     string
		wantAuth                       bool
	}{
		{name: "redirect host", requestURL: "https://other.example/resource", scheme: "https", host: "allowed.example"},
		{name: "redirect scheme", requestURL: "http://allowed.example/resource", scheme: "https", host: "allowed.example"},
		{name: "authorization failure", requestURL: "https://allowed.example/resource", scheme: "https", host: "allowed.example", status: http.StatusUnauthorized, wantAuth: true},
		{name: "header", requestURL: "https://allowed.example/resource", host: "allowed.example", wantHeader: "Bearer secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			transport := endpointTransport{scheme: tc.scheme, host: tc.host, headers: map[string]string{"Authorization": "Bearer secret"}, base: httpwire.RoundTripper(func(request *http.Request) (*http.Response, error) {
				called = true
				if tc.status != 0 {
					return &http.Response{StatusCode: tc.status}, nil
				}
				assert.Equal(t, tc.wantHeader, request.Header.Get("Authorization"))
				return &http.Response{StatusCode: http.StatusOK}, nil
			})}
			request, err := http.NewRequest(http.MethodGet, tc.requestURL, nil)
			require.NoError(t, err)
			_, err = transport.RoundTrip(request)
			if tc.wantAuth {
				var failure *acp.RequestError
				require.ErrorAs(t, err, &failure)
				assert.Equal(t, -32000, failure.Code)
			} else if tc.wantHeader == "" {
				require.Error(t, err)
				assert.False(t, called)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
