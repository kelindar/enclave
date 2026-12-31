package munito

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeResources(t *testing.T) {
	ref := sandbox.SandboxRef{Provider: Provider, ID: "sbx_1"}
	client := testRoutes(t,
		conformance.Exchange{Request: "POST /sandboxes", Response: `{"id":"sbx_1","status":"running","gpu":{"type":"L4","count":2}}`, Status: http.StatusCreated, JSON: `{"gpu":{"type":"L4","count":2},"timeout":600}`},
		conformance.Exchange{Request: "GET /sandboxes?after=sbx_0&limit=2&metadata=team%3Dgreen&metadata=job%3D42&status=running", Response: `{"object":"list","data":[{"id":"sbx_1","status":"running","template":"base","created_at":1700000000}],"first_id":"sbx_1","last_id":"sbx_1","has_more":false}`},
		conformance.Exchange{Request: "GET /sandboxes/sbx_1", Response: `{"id":"sbx_1","status":"running","template":"base","gpu":{"type":"L4","count":2},"networks":[{"id":"net_1","name":"app","dns_name":"web.app.internal","address":"fd00::1"}]}`},
		conformance.Exchange{Request: "POST /networks", Response: `{"id":"net_1","name":"app","members":[]}`, Status: http.StatusCreated, JSON: `{"name":"app"}`},
		conformance.Exchange{Request: "GET /networks", Response: `{"object":"list","data":[{"id":"net_1","name":"app","members":[{"id":"sbx_1","name":"web","dns_name":"web.app.internal","address":"fd00::1"}]}]}`},
		conformance.Exchange{Request: "GET /networks/net_1", Response: `{"id":"net_1","name":"app","members":[{"id":"sbx_1","name":"web","dns_name":"web.app.internal","address":"fd00::1"}]}`},
		conformance.Exchange{Request: "POST /sandboxes/sbx_1/networks/net_1", Response: `{"id":"sbx_1","status":"running","networks":[{"id":"net_1","name":"app","dns_name":"web.app.internal","address":"fd00::1"}]}`},
		conformance.Exchange{Request: "DELETE /sandboxes/sbx_1/networks/net_1", Response: `{"id":"sbx_1","status":"running","networks":[]}`},
		conformance.Exchange{Request: "DELETE /networks/net_1", Status: http.StatusNoContent},
		conformance.Exchange{Request: "POST /templates", Response: templateJSON(), Status: http.StatusAccepted, JSON: `{"name":"acme-agent","image":"ghcr.io/acme/agent:1.4","registry_auth":{"username":"acme","password":"token"}}`},
		conformance.Exchange{Request: "GET /templates", Response: `{"object":"list","data":[` + templateJSON() + `]}`},
		conformance.Exchange{Request: "GET /templates/acme-agent", Response: templateJSON()},
		conformance.Exchange{Request: "DELETE /templates/acme-agent", Status: http.StatusNoContent},
	)
	ctx := context.Background()

	created := testValue(t, func() (sandbox.SandboxRef, error) {
		return client.CreateWithOptions(ctx, CreateOptions{
			GPU:            &GPUOptions{Type: GPUTypeL4, Count: 2},
			TimeoutSeconds: 600,
		})
	})
	require.Equal(t, ref, created)

	page := testValue(t, func() (SandboxPage, error) {
		return client.ListSandboxes(ctx, SandboxListOptions{
			Status:   "running",
			Limit:    2,
			After:    "sbx_0",
			Metadata: []string{"team=green", "job=42"},
		})
	})
	require.False(t, page.HasMore)
	require.Equal(t, "sbx_1", page.LastID)
	require.Equal(t, int64(1700000000), *page.Data[0].CreatedAt)

	info := testValue(t, func() (SandboxInfo, error) { return client.GetSandbox(ctx, ref) })
	require.Equal(t, GPUOptions{Type: GPUTypeL4, Count: 2}, *info.GPU)
	require.Equal(t, "fd00::1", info.Networks[0].Address)

	network := testValue(t, func() (Network, error) { return client.CreateNetwork(ctx, "app") })
	require.Equal(t, "net_1", network.ID)
	networks := testValue(t, func() ([]Network, error) { return client.ListNetworks(ctx) })
	require.Len(t, networks[0].Members, 1)
	network = testValue(t, func() (Network, error) { return client.GetNetwork(ctx, "net_1") })
	require.Equal(t, "web.app.internal", network.Members[0].DNSName)
	joined := testValue(t, func() (SandboxInfo, error) { return client.JoinNetwork(ctx, ref, "net_1") })
	require.Equal(t, "fd00::1", joined.Networks[0].Address)
	left := testValue(t, func() (SandboxInfo, error) { return client.LeaveNetwork(ctx, ref, "net_1") })
	require.Empty(t, left.Networks)
	require.NoError(t, client.DeleteNetwork(ctx, "net_1"))

	template := testValue(t, func() (Template, error) {
		return client.CreateTemplate(ctx, CreateTemplateOptions{
			Name:         "acme-agent",
			Image:        "ghcr.io/acme/agent:1.4",
			RegistryAuth: &RegistryAuth{Username: "acme", Password: "token"},
		})
	})
	require.Equal(t, "ready", template.Status)
	require.NotNil(t, template.Build)
	templates := testValue(t, func() ([]Template, error) { return client.ListTemplates(ctx) })
	require.Len(t, templates, 1)
	template = testValue(t, func() (Template, error) { return client.GetTemplate(ctx, "acme-agent") })
	require.Equal(t, "sha256:4f1c", template.Digest)
	require.NoError(t, client.DeleteTemplate(ctx, "acme-agent"))

	t.Run("validation", func(t *testing.T) {
		invalidClient := testRoutes(t)
		_, err := invalidClient.CreateWithOptions(ctx, CreateOptions{GPU: &GPUOptions{Type: GPUTypeL4, Count: 9}})
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = invalidClient.CreateWithOptions(ctx, CreateOptions{GPU: &GPUOptions{Type: GPUTypeL4, Count: 1}, Internet: new(true)})
		require.ErrorIs(t, err, sandbox.ErrUnsupported)
		_, err = invalidClient.ListSandboxes(ctx, SandboxListOptions{Metadata: []string{"missing-equals"}})
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = invalidClient.CreateNetwork(ctx, "Bad_Name")
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = invalidClient.CreateTemplate(ctx, CreateTemplateOptions{Name: "base", Image: "ubuntu:24.04"})
		require.ErrorIs(t, err, sandbox.ErrInvalid)
		_, err = invalidClient.CreateWithOptions(ctx, CreateOptions{GPU: &GPUOptions{Type: "A100", Count: 1}})
		require.ErrorIs(t, err, sandbox.ErrUnsupported)
	})
}

func templateJSON() string {
	return `{"id":"tpl_1","object":"template","name":"acme-agent","status":"ready","version":1,"image":"ghcr.io/acme/agent:1.4","digest":"sha256:4f1c","size_bytes":412090368,"build":{"version":1,"image":"ghcr.io/acme/agent:1.4","status":"ready","digest":"sha256:4f1c","log":"","started_at":1700000000,"ended_at":1700000042},"created_at":1700000000,"updated_at":1700000042}`
}

func TestResolveRequest(t *testing.T) {
	const record = `{"id":"sbx_1","metadata":{"enclave_request_id":"fresh"}}`
	for name, body := range map[string]string{
		"unique":         `{"data":[` + record + `]}`,
		"missing":        `{"data":[]}`,
		"ambiguous":      `{"data":[` + record + "," + record + `]}`,
		"more pages":     `{"data":[` + record + `],"has_more":true}`,
		"wrong metadata": `{"data":[{"id":"sbx_1"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			client := testRoutes(t, conformance.Exchange{Request: "GET /sandboxes?limit=2&metadata=enclave_request_id%3Dfresh", Response: body})
			ref, err := client.ResolveRequest(t.Context(), "fresh")
			if name == "unique" {
				require.NoError(t, err)
				require.Equal(t, sandboxRef("sbx_1"), ref)
				return
			}
			require.ErrorIs(t, err, sandbox.ErrUnknown)
			require.Empty(t, ref)
		})
	}
}

func TestListFilters(t *testing.T) {
	for name, opts := range map[string]SandboxListOptions{
		"status": {Status: "bogus"}, "negative": {Limit: -1}, "too many": {Limit: 101}, "cursor": {After: "x\x00"},
		"empty field": {Metadata: []string{"a="}}, "nul": {Metadata: []string{"a=b\x00"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := testRoutes(t).ListSandboxes(t.Context(), opts)
			assert.ErrorIs(t, err, sandbox.ErrInvalid)
		})
	}
	c := testRoutes(t, conformance.Exchange{Request: "GET /sandboxes", Response: `[{"id":"a"}]`}, conformance.Exchange{Request: "GET /sandboxes", Response: "1"})
	_, err := c.ListSandboxes(t.Context(), SandboxListOptions{}, SandboxListOptions{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	page, err := c.ListSandboxes(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []SandboxInfo{{ID: "a"}}, page.Data)
	_, err = c.ListSandboxes(t.Context())
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	_, err = c.ResolveRequest(t.Context(), "")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestResourceLists(t *testing.T) {
	for name, body := range map[string]string{
		"scalar": "1", "missing": "{}", "null": `{"data":null}`, "bad field": `{"data":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := testRoutes(t, conformance.Exchange{Request: "GET /networks", Response: body})
			_, err := c.ListNetworks(t.Context())
			assert.ErrorIs(t, err, sandbox.ErrUnknown)
		})
	}
	for _, name := range []string{"", strings.Repeat("a", 64), "-first", "last-", "a.", "high{", "?"} {
		assert.ErrorIs(t, validateDNSLabel("test", name), sandbox.ErrInvalid)
	}
	assert.NoError(t, validateDNSLabel("test", "a-1"))
	_, err := testRoutes(t).JoinNetwork(t.Context(), fixtureRef, "..")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}
