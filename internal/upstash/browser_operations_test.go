package upstash

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBrowserTabOperations(t *testing.T) {
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/browser/tabs", JSON: `{"url":"https://example.com","wait_until":"networkidle","timeout":45000}`, Response: `{"id":"tab-1","url":"https://example.com","title":"Example"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/browser/goto", JSON: `{"url":"https://example.com/pricing","tab":"tab-1"}`, Response: `{"title":"Pricing","url":"https://example.com/pricing","text":"Pricing","links":[{"text":"Docs","href":"https://example.com/docs"}]}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/browser/content?tab=tab-1", Response: `{"title":"Pricing","url":"https://example.com/pricing","text":"Pricing"}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/browser/screenshot?encoding=base64&tab=tab-1", Response: `{"data":"AQID"}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/browser/screenshot?encoding=base64&full_page=true&tab=tab-1", Response: `{"data":"AQID"}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/browser/tabs", Response: `{"tabs":[{"id":"tab-1","url":"https://example.com","title":"Example"},{"id":"tab-2","url":"about:blank"}]}`},
		conformance.Exchange{Request: "DELETE /v2/box/box_1/browser/tabs/tab-1", Status: http.StatusNoContent},
		conformance.Exchange{Request: "POST /v2/box/box_1/browser/connect", Response: `{"cdp_url":"wss://box.example/cdp?token=secret"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/browser/screencast", JSON: `{"tab":"tab-1"}`, Response: `{"screencast_url":"https://box.example/view?token=secret"}`},
	)

	ctx := t.Context()
	tab, err := client.CreateBrowserTab(ctx, ref(), "https://example.com", BrowserTabOptions{WaitUntil: "networkidle", Timeout: new(45000)})
	require.NoError(t, err)
	assert.Equal(t, BrowserTab{ID: "tab-1", URL: "https://example.com", Title: "Example"}, tab)
	content, err := client.NavigateBrowserTab(ctx, ref(), tab.ID, "https://example.com/pricing")
	require.NoError(t, err)
	assert.Equal(t, "Pricing", content.Title)
	assert.Len(t, content.Links, 1)
	content, err = client.BrowserTabContent(ctx, ref(), tab.ID)
	require.NoError(t, err)
	assert.Equal(t, "Pricing", content.Text)
	png, err := client.ScreenshotBrowserTab(ctx, ref(), tab.ID, BrowserScreenshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2, 3}, png)
	encoded, err := client.ScreenshotBrowserTabBase64(ctx, ref(), tab.ID, BrowserScreenshotOptions{FullPage: true})
	require.NoError(t, err)
	assert.Equal(t, base64.StdEncoding.EncodeToString([]byte{1, 2, 3}), encoded)
	tabs, err := client.ListBrowserTabs(ctx, ref())
	require.NoError(t, err)
	require.Len(t, tabs, 2)
	assert.Equal(t, "tab-2", tabs[1].ID)
	require.NoError(t, client.CloseBrowserTab(ctx, ref(), tab.ID))
	cdpURL, err := client.BrowserCDPURL(ctx, ref())
	require.NoError(t, err)
	assert.NotEmpty(t, cdpURL)
	screencastURL, err := client.BrowserScreencastURL(ctx, ref(), tab.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, screencastURL)
}

func TestBrowserInvalidInputs(t *testing.T) {
	client := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box/box_1/browser/screenshot?encoding=base64&tab=tab-1", Response: `{"data":"%%%"}`})
	_, err := client.CreateBrowserTab(t.Context(), ref(), "", BrowserTabOptions{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = client.BrowserTabContent(t.Context(), ref(), "bad/id")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	_, err = client.ScreenshotBrowserTab(t.Context(), ref(), "tab-1", BrowserScreenshotOptions{})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
}
