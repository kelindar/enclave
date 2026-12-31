package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	urlpkg "net/url"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

type turnIDKey struct{}

func turnContext(ctx context.Context, meta acp.Meta) (context.Context, error) {
	if _, ok := meta[einowire.TurnKey]; !ok {
		return ctx, nil
	}
	var id string
	if meta.Get(einowire.TurnKey, &id) != nil || !einowire.ValidTurnID(id) {
		return nil, acp.NewInvalidParams(nil)
	}
	return context.WithValue(ctx, turnIDKey{}, id), nil
}

func endpointClient(rawURL string, values []acp.HttpHeader) (*http.Client, error) {
	parsed, err := urlpkg.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" && parsed.Scheme != "http" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid MCP endpoint %q", rawURL)
	}
	result := make(map[string]string, len(values))
	for _, item := range values {
		if strings.EqualFold(item.Name, einowire.TurnHeader) {
			return nil, errors.New("reserved turn header")
		}
		result[item.Name] = item.Value
	}
	return &http.Client{
		Transport:     endpointTransport{base: http.DefaultTransport, scheme: parsed.Scheme, host: parsed.Host, headers: result},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

type endpointTransport struct {
	base    http.RoundTripper
	scheme  string
	host    string
	headers map[string]string
}

func (t endpointTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != t.host || t.scheme != "" && req.URL.Scheme != t.scheme {
		return nil, errors.New("request redirected outside configured endpoint")
	}
	response, err := t.base.RoundTrip(t.request(req))
	if err != nil || response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden {
		return response, err
	}
	if response.Body != nil {
		if err := response.Body.Close(); err != nil {
			slog.Debug("Failed to close rejected response body")
		}
	}
	return nil, acp.NewAuthRequired(nil)
}

// Apply credentials and the current turn without modifying the caller's request.
func (t endpointTransport) request(req *http.Request) *http.Request {
	clone := req.Clone(req.Context())
	for key, value := range t.headers {
		if value == "" {
			clone.Header.Del(key)
			continue
		}
		clone.Header.Set(key, value)
	}
	clone.Header.Del(einowire.TurnHeader)
	if id, ok := req.Context().Value(turnIDKey{}).(string); ok && id != "" {
		clone.Header.Set(einowire.TurnHeader, id)
	}
	return clone
}

func protocolError(err error) error {
	var protocol *acp.RequestError
	if errors.As(err, &protocol) {
		return protocol
	}
	return err
}
