package cloudflare

import (
	"testing"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	for name, tc := range map[string]struct {
		body string
		call func(*Client) error
	}{
		"start":      {"{}", func(c *Client) error { return c.Start(ctx, demoRef) }},
		"stop":       {"{}", func(c *Client) error { return c.Stop(ctx, demoRef) }},
		"inactivity": {`{"timeout_ms":21600000}`, func(c *Client) error { return c.SetInactivityTimeout(ctx, demoRef, 6*time.Hour) }},
		"restore":    {`{"id":"checkpoint"}`, func(c *Client) error { return c.Restore(ctx, demoRef, "checkpoint") }},
	} {
		t.Run(name, func(t *testing.T) { assert.NoError(t, tc.call(controlFixture(t, name, tc.body, ""))) })
	}
	c := controlFixture(t, "snapshot", `{"name":"before"}`, `{"id":"checkpoint","size":42}`)
	snapshot, err := c.Snapshot(ctx, demoRef, "before")
	require.NoError(t, err)
	assert.Equal(t, Snapshot{ID: "checkpoint", Size: 42}, snapshot)

	c = bridgeFixture(t, capabilitiesReply, conformance.Exchange{Request: "DELETE /v1/sandboxes/demo", Status: 404})
	assert.NoError(t, c.Delete(ctx, demoRef))
	assert.ErrorIs(t, c.Delete(ctx, sandbox.SandboxRef{}), sandbox.ErrInvalid)
	for _, timeout := range []time.Duration{-time.Millisecond, 6*time.Hour + time.Millisecond} {
		assert.ErrorIs(t, c.StartWithOptions(ctx, demoRef, StartOptions{InactivityMS: timeout.Milliseconds()}), sandbox.ErrInvalid)
		assert.ErrorIs(t, c.SetInactivityTimeout(ctx, demoRef, timeout), sandbox.ErrInvalid)
	}
	assert.ErrorIs(t, c.SetInactivityTimeout(ctx, demoRef, time.Nanosecond), sandbox.ErrInvalid)
}

func TestPreviewURLs(t *testing.T) {
	for name, address := range map[string]string{
		"invalid": "%", "scheme": "http://host/", "missing host": "https:///file",
		"credentials": "https://u@host/", "fragment": "https://host/#secret", "query": "https://host/?key=secret",
	} {
		t.Run(name, func(t *testing.T) {
			c := bridgeFixture(t, conformance.Exchange{Request: capabilitiesReply.Request, Response: `{"version":1,"operations":["previews"]}`},
				conformance.Exchange{Request: "GET /v1/sandboxes/demo/preview?port=80", Response: `{"url":"` + address + `"}`})
			got, err := c.PreviewURL(t.Context(), demoRef, 80)
			assert.ErrorIs(t, err, sandbox.ErrTemporary)
			assert.Nil(t, got)
		})
	}
}

func TestRejectedCreate(t *testing.T) {
	_, err := New(Config{Endpoint: "not-a-url"})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	for status, kind := range map[int]error{422: sandbox.ErrInvalid, 501: sandbox.ErrUnsupported, 503: sandbox.ErrUnknown} {
		t.Run(kind.Error(), func(t *testing.T) {
			c := bridgeFixture(t, capabilitiesReply, conformance.Exchange{Request: "PUT /v1/sandboxes/demo", Status: status})
			ref, err := c.Create(t.Context(), sandbox.CreateOptions{RequestID: demoRef.ID})
			assert.ErrorIs(t, err, kind)
			assert.Equal(t, status == 503, ref.ID == demoRef.ID)
		})
	}
}
