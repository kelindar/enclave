package sprites

import (
	"io"
	"net/http"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeListing(t *testing.T) {
	transport := &struct{ http.RoundTripper }{spriteTransport(t, conformance.Exchange{
		Request:  "GET /v1/sprites?continuation_token=first&max_results=10&prefix=exist",
		Response: `{"sprites":[{"id":"immutable","name":"existing","status":"running","primary_region":"iad"}],"next_continuation_token":"next"}`,
	})}
	configured := &http.Client{Transport: transport}
	client, err := New(Config{Token: "secret", HTTPClient: configured})
	require.NoError(t, err)
	page, err := client.ListSprites(t.Context(), ListOptions{Prefix: "exist", Limit: 10, Cursor: "first"})
	require.NoError(t, err)
	require.Len(t, page.Sprites, 1)
	assert.Equal(t, sandbox.SandboxRef{Provider: provider, ID: "immutable", Name: "existing"}, page.Sprites[0].Ref)
	assert.Equal(t, "next", page.NextCursor)
	assert.Same(t, transport, client.http.Transport)
	assert.Same(t, transport, configured.Transport)
}

func TestURLSettings(t *testing.T) {
	const record = `{"id":"sprite-1","name":"sprite-1","url":"https://feed.sprites.app","url_settings":{"auth":"sprite"}}`
	lookup := conformance.Exchange{Request: "GET /v1/sprites/sprite-1", Response: record}
	client := spriteRoutes(t, lookup, lookup,
		conformance.Exchange{Request: "PUT /v1/sprites/sprite-1", JSON: `{"url_settings":{"auth":"public"}}`, Response: record},
	)
	ref := testRef()
	address, settings, err := client.GetURL(t.Context(), ref)
	require.NoError(t, err)
	require.NotNil(t, settings)
	assert.Equal(t, "https://feed.sprites.app", address)
	assert.Equal(t, SpriteURLAuth, settings.Auth)
	err = client.Update(t.Context(), ref, UpdateOptions{URLSettings: &URLSettings{Auth: ""}})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	require.NoError(t, client.Update(t.Context(), ref, UpdateOptions{URLSettings: &URLSettings{Auth: PublicURLAuth}}))
}

func TestNativeMutationGuard(t *testing.T) {
	client := spriteRoutes(t, lookupReply("replacement"))
	assert.ErrorIs(t, client.SetNetworkPolicy(t.Context(), testRef(), NetworkPolicy{}), sandbox.ErrStale)
}

func TestListingErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status    int
		body      string
		err, want error
	}{
		"authorization": {403, `{"error":"denied"}`, nil, sandbox.ErrAuth},
		"rate limit":    {429, `{"error":"slow"}`, nil, sandbox.ErrRateLimit},
		"bad query":     {400, `{"error":"invalid"}`, nil, sandbox.ErrInvalid},
		"transport":     {0, "", io.ErrUnexpectedEOF, sandbox.ErrTemporary},
		"missing id":    {200, `{"sprites":[{"name":"demo"}]}`, nil, sandbox.ErrTemporary},
		"missing name":  {200, `{"sprites":[{"id":"id"}]}`, nil, sandbox.ErrTemporary},
	} {
		t.Run(name, func(t *testing.T) {
			c := spriteRoutes(t, conformance.Exchange{Request: "GET /v1/sprites", Status: tc.status, Response: tc.body, Err: tc.err})
			_, err := c.ListSprites(t.Context(), ListOptions{})
			assert.ErrorIs(t, err, tc.want)
		})
	}
	c, err := New(Config{Authenticate: func(*http.Request) error { return io.ErrClosedPipe }})
	require.NoError(t, err)
	_, err = c.ListSprites(t.Context(), ListOptions{})
	assert.ErrorIs(t, err, sandbox.ErrAuth)
	_, err = c.ListSprites(t.Context(), ListOptions{Limit: -1})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestPolicies(t *testing.T) {
	ref, ctx := testRef(), t.Context()
	const rules = `{"rules":[{"domain":"example.com","action":"allow"}]}`
	c := verifiedRoutes(t,
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/policy/network", Response: rules},
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/policy/network", JSON: rules},
		conformance.Exchange{Request: "PUT /v1/sprites/sprite-1", JSON: `{"labels":[]}`},
		conformance.Exchange{Request: "PUT /v1/sprites/sprite-1", JSON: `{"labels":["ok"]}`})
	policy, err := c.GetNetworkPolicy(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, []NetworkPolicyRule{{Domain: "example.com", Action: "allow"}}, policy.Rules)
	assert.NoError(t, c.UpdateNetworkPolicy(ctx, ref, policy))
	var labels []string
	assert.NoError(t, c.Update(ctx, ref, UpdateOptions{Labels: &labels}))
	assert.Nil(t, labels)
	assert.NoError(t, c.Update(ctx, ref, UpdateOptions{Labels: &[]string{"ok"}}))
}

func TestPolicyResponse(t *testing.T) {
	c := verifiedRoutes(t, conformance.Exchange{Request: "POST /v1/sprites/sprite-1/policy/network", ResponseBody: iotest.ErrReader(io.ErrClosedPipe)})
	err := c.SetNetworkPolicy(t.Context(), testRef(), NetworkPolicy{})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
}
