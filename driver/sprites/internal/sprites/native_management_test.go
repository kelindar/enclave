package sprites

import (
	"net/http"
	"testing"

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

func TestPolicyNative(t *testing.T) {
	client := spriteRoutes(t,
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/policy/resources", Response: `{"memory":{"limit_mb":256,"autoscale":true}}`},
		lookupReply("sprite-1"),
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/policy/privileges", JSON: `{"profile":"minimal","noNewPrivileges":true}`, Status: http.StatusNoContent},
	)
	policy, err := client.GetResourcesPolicy(t.Context(), testRef())
	require.NoError(t, err)
	assert.Equal(t, MemoryPolicy{LimitMB: 256, Autoscale: true}, policy.Memory)
	require.NoError(t, client.SetPrivilegesPolicy(t.Context(), testRef(), PrivilegesPolicy{Profile: "minimal", NoNewPrivileges: true}))
}

func TestNativeMutationGuard(t *testing.T) {
	client := spriteRoutes(t, lookupReply("replacement"))
	assert.ErrorIs(t, client.RenameFile(t.Context(), testRef(), "/a", "/b"), sandbox.ErrStale)
}
