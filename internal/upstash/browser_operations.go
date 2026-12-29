package upstash

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

type BrowserTab struct {
	ID    string `json:"id"`
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
}
type BrowserTabOptions struct {
	WaitUntil string `json:"wait_until,omitempty"`
	Timeout   *int   `json:"timeout,omitempty"`
}
type BrowserLink struct {
	Text string `json:"text"`
	Href string `json:"href"`
}
type BrowserContent struct {
	Title string        `json:"title"`
	URL   string        `json:"url"`
	Text  string        `json:"text"`
	Links []BrowserLink `json:"links,omitempty"`
}
type BrowserScreenshotOptions struct {
	FullPage bool
}

func (c *Client) CreateBrowserTab(ctx context.Context, ref sandbox.SandboxRef, targetURL string, opts BrowserTabOptions) (BrowserTab, error) {
	target := boxRoute(ref, validateBrowserURL(targetURL), validateBrowserTabOptions(opts)).Append("/browser/tabs")
	return boxValue[BrowserTab](c, ctx, http.MethodPost, target, struct {
		URL string `json:"url"`
		BrowserTabOptions
	}{targetURL, opts})
}
func (c *Client) ListBrowserTabs(ctx context.Context, ref sandbox.SandboxRef) ([]BrowserTab, error) {
	response, err := boxValue[struct {
		Tabs []BrowserTab `json:"tabs"`
	}](c, ctx, http.MethodGet, boxRoute(ref).Append("/browser/tabs"), nil)
	return response.Tabs, err
}
func (c *Client) NavigateBrowserTab(ctx context.Context, ref sandbox.SandboxRef, tabID, targetURL string) (BrowserContent, error) {
	return boxValue[BrowserContent](c, ctx, http.MethodPost, boxRoute(ref, validateBrowserTabID(tabID), validateBrowserURL(targetURL)).Append("/browser/goto"), map[string]any{
		"url": targetURL,
		"tab": tabID,
	})
}
func (c *Client) BrowserTabContent(ctx context.Context, ref sandbox.SandboxRef, tabID string) (BrowserContent, error) {
	query := url.Values{"tab": []string{tabID}}
	return boxValue[BrowserContent](c, ctx, http.MethodGet, boxRoute(ref, validateBrowserTabID(tabID)).Append("/browser/content").WithQuery(query), nil)
}
func (c *Client) ScreenshotBrowserTab(ctx context.Context, ref sandbox.SandboxRef, tabID string, opts BrowserScreenshotOptions) ([]byte, error) {
	encoded, err := c.ScreenshotBrowserTabBase64(ctx, ref, tabID, opts)
	if err != nil {
		return nil, err
	}
	data, decodeErr := base64.StdEncoding.DecodeString(encoded)
	if decodeErr != nil {
		return nil, &sandbox.Error{Op: "decode Upstash browser screenshot", Kind: sandbox.ErrUnknown, Outcome: sandbox.Confirmed, Cause: decodeErr}
	}
	return data, nil
}
func (c *Client) ScreenshotBrowserTabBase64(ctx context.Context, ref sandbox.SandboxRef, tabID string, opts BrowserScreenshotOptions) (string, error) {
	query := url.Values{
		"encoding": []string{"base64"},
		"tab":      []string{tabID},
	}
	httpwire.SetQueryFlag(query, "full_page", opts.FullPage)
	response, err := boxValue[struct {
		Data string `json:"data"`
	}](c, ctx, http.MethodGet, boxRoute(ref, validateBrowserTabID(tabID)).Append("/browser/screenshot").WithQuery(query), nil)
	return browserResponseValue(response.Data, err, "read Upstash browser screenshot")
}
func (c *Client) CloseBrowserTab(ctx context.Context, ref sandbox.SandboxRef, tabID string) error {
	return c.doJSON(ctx, http.MethodDelete, boxRoute(ref, validateBrowserTabID(tabID)).Append("/browser/tabs/"+pathID(tabID)), nil, nil)
}
func (c *Client) BrowserCDPURL(ctx context.Context, ref sandbox.SandboxRef) (string, error) {
	response, err := boxValue[struct {
		URL string `json:"cdp_url"`
	}](c, ctx, http.MethodPost, boxRoute(ref).Append("/browser/connect"), map[string]any{})
	return browserResponseValue(response.URL, err, "connect Upstash browser")
}
func (c *Client) BrowserScreencastURL(ctx context.Context, ref sandbox.SandboxRef, tabID string) (string, error) {
	body := map[string]string{}
	var validation error
	if tabID != "" {
		validation = validateBrowserTabID(tabID)
		body["tab"] = tabID
	}
	response, err := boxValue[struct {
		URL string `json:"screencast_url"`
	}](c, ctx, http.MethodPost, boxRoute(ref, validation).Append("/browser/screencast"), body)
	return browserResponseValue(response.URL, err, "create Upstash browser screencast")
}
func browserResponseValue(value string, err error, op string) (string, error) {
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", &sandbox.Error{Op: op, Kind: sandbox.ErrUnknown, Outcome: sandbox.Confirmed}
	}
	return value, nil
}
func validateBrowserURL(targetURL string) error {
	// Validate the URL syntax without requiring a host (for example, about:blank).
	if _, err := url.Parse(targetURL); err != nil || strings.TrimSpace(targetURL) == "" || strings.ContainsRune(targetURL, 0) {
		return httpwire.Invalid("validate Upstash navigate browser")
	}
	return nil
}
func validateBrowserTabOptions(opts BrowserTabOptions) error {
	switch opts.WaitUntil {
	case "", "load", "domcontentloaded", "networkidle":
		if opts.Timeout == nil || *opts.Timeout >= 0 {
			return nil
		}
	}
	return httpwire.Invalid("validate Upstash create browser tab")
}
func validateBrowserTabID(tabID string) error {
	if strings.TrimSpace(tabID) == "" || !httpwire.ValidSegment(tabID) {
		return httpwire.Invalid("validate Upstash address browser tab")
	}
	return nil
}
