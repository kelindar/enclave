package conformance

import (
	"cmp"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/httpwire"
	"github.com/stretchr/testify/require"
)

// Exchange verifies one HTTP request and provides a canned response.
// Request uses the form "METHOD /path?query". JSON is checked when supplied.
type Exchange struct {
	Request         string
	JSON            string
	Response        string
	ResponseBody    io.Reader
	Status          int
	Err             error
	Check           func(*http.Request)
	ResponseHeaders http.Header
}

type Transport = httpwire.RoundTripper

func HTTP(t *testing.T, headers http.Header, remaining ...Exchange) Transport {
	t.Helper()
	t.Cleanup(func() { require.Empty(t, remaining, "expected HTTP requests were not sent") })
	return func(req *http.Request) (*http.Response, error) {
		actual := req.Method + " " + req.URL.RequestURI()
		require.NotEmpty(t, remaining, "unexpected request: %s", actual)
		exchange := remaining[0]
		remaining = remaining[1:]
		require.Equal(t, exchange.Request, actual)
		for key, want := range headers {
			require.Equal(t, want, req.Header.Values(key), "header %s", key)
		}
		if exchange.JSON != "" {
			require.NotNil(t, req.Body)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, exchange.JSON, string(body))
		}
		if exchange.Check != nil {
			exchange.Check(req)
		}
		if exchange.Err != nil {
			return nil, exchange.Err
		}
		body := exchange.ResponseBody
		if body == nil {
			body = strings.NewReader(exchange.Response)
		}
		status := cmp.Or(exchange.Status, http.StatusOK)
		return &http.Response{
			StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status),
			Header: exchange.ResponseHeaders.Clone(), Body: io.NopCloser(body), Request: req,
		}, nil
	}
}

// Serve routes requests made by native constructors to an in-memory handler.
// Use only in serial tests. Each test package has its own process.
func Serve(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = Transport(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler(rec, req)
		resp := rec.Result()
		resp.Request = req
		return resp, nil
	})
}
