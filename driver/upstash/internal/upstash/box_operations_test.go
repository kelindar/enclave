package upstash

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/kelindar/enclave/internal/demoenv"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveLostCreate(t *testing.T) {
	const name = "non-reused-enclave-test-name"
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box", JSON: `{"name":"` + name + `"}`, Err: io.ErrUnexpectedEOF},
		conformance.Exchange{Request: "GET /v2/box/" + name, Response: `{"id":"box_1","name":"` + name + `","status":"idle"}`},
	)

	_, err := client.CreateWithOptions(t.Context(), CreateOptions{Name: name})
	assert.ErrorIs(t, err, sandbox.ErrUnknown)
	ref, err := client.ResolveName(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, "box_1", ref.ID)
}

func TestPolicyValidation(t *testing.T) {
	client := boxRoutes(t)
	policy := NetworkPolicy{Mode: "allow-all", DeniedCIDRs: []string{"0.0.0.0/0"}}
	_, err := client.CreateFromSnapshot(context.Background(), "snapshot", RestoreOptions{NetworkPolicy: &policy})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	assert.Equal(t, sandbox.Running, statusFor("idle").State)
}

// These native endpoints only serve protocol fixtures and compile-checked
// examples. Keep them off the adapter used by the SDK.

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

type GitCloneOptions struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	Depth  int    `json:"depth,omitempty"`
	Folder string `json:"folder,omitempty"`
}

type GitCommitOptions struct {
	Message     string `json:"message"`
	AuthorName  string `json:"author_name,omitempty"`
	AuthorEmail string `json:"author_email,omitempty"`
	Folder      string `json:"folder,omitempty"`
}

type GitConfigUpdate struct {
	UserName  string `json:"git_user_name,omitempty"`
	UserEmail string `json:"git_user_email,omitempty"`
}

type GitConfig struct {
	UserName  string `json:"git_user_name"`
	UserEmail string `json:"git_user_email"`
}

type GitCommitResult struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
}

type PullRequest struct {
	URL     string `json:"url"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Base    string `json:"base"`
	Warning string `json:"warning,omitempty"`
}

type Issue struct {
	URL     string `json:"url"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Warning string `json:"warning,omitempty"`
}

type GitPROptions struct {
	Title  string   `json:"title"`
	Body   string   `json:"body,omitempty"`
	Base   string   `json:"base,omitempty"`
	Attach []string `json:"attach,omitempty"`
	Folder string   `json:"folder,omitempty"`
}

type GitIssueOptions struct {
	Title  string   `json:"title"`
	Body   string   `json:"body,omitempty"`
	Attach []string `json:"attach,omitempty"`
	Folder string   `json:"folder,omitempty"`
}

type GitExecResult struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}

type GitCheckoutOptions struct {
	Branch string `json:"branch"`
	Folder string `json:"folder,omitempty"`
}

func (c *Client) GitClone(ctx context.Context, ref sandbox.SandboxRef, opts GitCloneOptions) error {
	if strings.TrimSpace(opts.Repo) == "" || strings.ContainsRune(opts.Repo, 0) || opts.Depth < 0 {
		return httpwire.Invalid("validate Upstash clone repository")
	}
	target := boxRoute(ref, validateGitBranch(opts.Branch), validateGitFolder(opts.Folder)).Append("/git/clone")
	return c.doJSON(ctx, http.MethodPost, target, opts, nil)
}

func (c *Client) GitDiff(ctx context.Context, ref sandbox.SandboxRef, folder string) (string, error) {
	response, err := boxValue[struct {
		Diff string `json:"diff"`
	}](c, ctx, http.MethodGet, boxRoute(ref, validateGitFolder(folder)).Append(gitQuery("/git/diff", folder)), nil)
	return response.Diff, err
}

func (c *Client) GitStatus(ctx context.Context, ref sandbox.SandboxRef, folder string) (string, error) {
	response, err := boxValue[struct {
		Status string `json:"status"`
	}](c, ctx, http.MethodGet, boxRoute(ref, validateGitFolder(folder)).Append(gitQuery("/git/status", folder)), nil)
	return response.Status, err
}

func (c *Client) GitCommit(ctx context.Context, ref sandbox.SandboxRef, opts GitCommitOptions) (GitCommitResult, error) {
	if strings.TrimSpace(opts.Message) == "" || strings.ContainsRune(opts.Message, 0) ||
		strings.ContainsRune(opts.AuthorName, 0) || strings.ContainsRune(opts.AuthorEmail, 0) {
		return GitCommitResult{}, httpwire.Invalid("validate Upstash commit changes")
	}
	return boxValue[GitCommitResult](c, ctx, http.MethodPost, boxRoute(ref, validateGitFolder(opts.Folder)).Append("/git/commit"), opts)
}

func (c *Client) GitUpdateConfig(ctx context.Context, ref sandbox.SandboxRef, opts GitConfigUpdate) (GitConfig, error) {
	if strings.TrimSpace(opts.UserName) == "" && strings.TrimSpace(opts.UserEmail) == "" {
		return GitConfig{}, httpwire.Invalid("validate Upstash update git config")
	}
	return boxValue[GitConfig](c, ctx, http.MethodPut, boxRoute(ref).Append("/config/git"), opts)
}

func (c *Client) GitPush(ctx context.Context, ref sandbox.SandboxRef, branch, folder string) error {
	return c.doJSON(ctx, http.MethodPost, boxRoute(ref, validateGitBranch(branch), validateGitFolder(folder)).Append("/git/push"), gitBranchOptions{Branch: branch, Folder: folder}, nil)
}

func (c *Client) GitCreatePR(ctx context.Context, ref sandbox.SandboxRef, opts GitPROptions) (PullRequest, error) {
	return boxValue[PullRequest](c, ctx, http.MethodPost, boxRoute(ref, validateGitPublish("create pull request", opts.Title, opts.Body, opts.Base, opts.Folder, opts.Attach)).Append("/git/create-pr"), opts)
}

func (c *Client) GitCreateIssue(ctx context.Context, ref sandbox.SandboxRef, opts GitIssueOptions) (Issue, error) {
	return boxValue[Issue](c, ctx, http.MethodPost, boxRoute(ref, validateGitPublish("create issue", opts.Title, opts.Body, "", opts.Folder, opts.Attach)).Append("/git/create-issue"), opts)
}

func (c *Client) GitExec(ctx context.Context, ref sandbox.SandboxRef, args []string, folder string) (GitExecResult, error) {
	if len(args) == 0 || slices.ContainsFunc(args, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
		return GitExecResult{}, httpwire.Invalid("validate Upstash execute git command")
	}
	target := boxRoute(ref, validateGitFolder(folder)).Append("/git/exec")
	return boxValue[GitExecResult](c, ctx, http.MethodPost, target, gitExecOptions{Args: args, Folder: folder})
}

func (c *Client) GitCheckout(ctx context.Context, ref sandbox.SandboxRef, opts GitCheckoutOptions) error {
	return c.doJSON(ctx, http.MethodPost, boxRoute(ref, validateGitBranch(opts.Branch), validateGitFolder(opts.Folder)).Append("/git/checkout"), opts, nil)
}

type gitBranchOptions struct {
	Branch string `json:"branch,omitempty"`
	Folder string `json:"folder,omitempty"`
}

type gitExecOptions struct {
	Args   []string `json:"args"`
	Folder string   `json:"folder,omitempty"`
}

func gitQuery(path, folder string) string {
	if folder == "" {
		return path
	}
	return path + "?" + url.Values{"folder": {folder}}.Encode()
}

func validateGitPublish(op, title, body, base, folder string, attachments []string) error {
	if strings.TrimSpace(title) == "" || strings.ContainsRune(title, 0) || strings.ContainsRune(body, 0) || strings.ContainsRune(base, 0) {
		return httpwire.Invalid("validate Upstash " + op)
	}
	if slices.ContainsFunc(attachments, func(path string) bool {
		return strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0)
	}) {
		return httpwire.Invalid("validate Upstash validate git attachment")
	}
	return validateGitFolder(folder)
}

func validateGitBranch(branch string) error {
	if strings.ContainsRune(branch, 0) {
		return httpwire.Invalid("validate Upstash validate git branch")
	}
	return nil
}

func validateGitFolder(folder string) error {
	if strings.ContainsRune(folder, 0) {
		return httpwire.Invalid("validate Upstash validate git folder")
	}
	return nil
}

func TestGitNativeOperations(t *testing.T) {
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/git/clone", JSON: `{"repo":"owner/repo","branch":"main","depth":1,"folder":"app"}`, Status: http.StatusNoContent},
		conformance.Exchange{Request: "GET /v2/box/box_1/git/diff?folder=app", Response: `{"diff":"+new"}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/git/status?folder=app", Response: `{"status":"M main.go"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/commit", JSON: `{"message":"fix","author_name":"Jane","author_email":"jane@example.com","folder":"app"}`, Response: `{"sha":"abc123","message":"fix"}`},
		conformance.Exchange{Request: "PUT /v2/box/box_1/config/git", JSON: `{"git_user_name":"Jane","git_user_email":"jane@example.com"}`, Response: `{"git_user_name":"Jane","git_user_email":"jane@example.com"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/push", JSON: `{"branch":"main","folder":"app"}`, Status: http.StatusNoContent},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/create-pr", JSON: `{"title":"Fix","body":"details","base":"main","attach":["shot.png#error"],"folder":"app"}`, Response: `{"url":"https://github.com/o/r/pull/3","number":3,"title":"Fix","base":"main","warning":"attachment warning"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/create-issue", JSON: `{"title":"Bug","body":"details","folder":"app"}`, Response: `{"url":"https://github.com/o/r/issues/4","number":4,"title":"Bug"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/exec", JSON: `{"args":["log","-1"],"folder":"app"}`, Response: `{"output":"not a repo","exit_code":128}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/git/checkout", JSON: `{"branch":"feature","folder":"app"}`, Status: http.StatusNoContent},
	)

	ctx := t.Context()
	require.NoError(t, client.GitClone(ctx, ref(), GitCloneOptions{Repo: "owner/repo", Branch: "main", Depth: 1, Folder: "app"}))
	diff, err := client.GitDiff(ctx, ref(), "app")
	require.NoError(t, err)
	assert.Equal(t, "+new", diff)
	status, err := client.GitStatus(ctx, ref(), "app")
	require.NoError(t, err)
	assert.Equal(t, "M main.go", status)
	commit, err := client.GitCommit(ctx, ref(), GitCommitOptions{Message: "fix", AuthorName: "Jane", AuthorEmail: "jane@example.com", Folder: "app"})
	require.NoError(t, err)
	assert.Equal(t, "abc123", commit.SHA)
	config, err := client.GitUpdateConfig(ctx, ref(), GitConfigUpdate{UserName: "Jane", UserEmail: "jane@example.com"})
	require.NoError(t, err)
	assert.Equal(t, "Jane", config.UserName)
	require.NoError(t, client.GitPush(ctx, ref(), "main", "app"))
	pr, err := client.GitCreatePR(ctx, ref(), GitPROptions{Title: "Fix", Body: "details", Base: "main", Attach: []string{"shot.png#error"}, Folder: "app"})
	require.NoError(t, err)
	assert.Equal(t, 3, pr.Number)
	assert.NotEmpty(t, pr.Warning)
	issue, err := client.GitCreateIssue(ctx, ref(), GitIssueOptions{Title: "Bug", Body: "details", Folder: "app"})
	require.NoError(t, err)
	assert.Equal(t, 4, issue.Number)
	result, err := client.GitExec(ctx, ref(), []string{"log", "-1"}, "app")
	require.NoError(t, err)
	assert.Equal(t, 128, result.ExitCode)
	require.NoError(t, client.GitCheckout(ctx, ref(), GitCheckoutOptions{Branch: "feature", Folder: "app"}))
}

func TestGitInvalidInputs(t *testing.T) {
	client := boxRoutes(t)
	tests := []struct {
		name string
		call func() error
	}{
		{name: "exec", call: func() error { _, err := client.GitExec(t.Context(), ref(), nil, ""); return err }},
		{name: "clone", call: func() error { return client.GitClone(t.Context(), ref(), GitCloneOptions{Repo: "repo", Depth: -1}) }},
		{name: "config", call: func() error { _, err := client.GitUpdateConfig(t.Context(), ref(), GitConfigUpdate{}); return err }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.ErrorIs(t, test.call(), sandbox.ErrInvalid)
		})
	}
}

type Schedule struct {
	ID            string   `json:"id"`
	BoxID         string   `json:"box_id"`
	Type          string   `json:"type"`
	Cron          string   `json:"cron"`
	Command       []string `json:"command"`
	Folder        string   `json:"folder"`
	Status        string   `json:"status"`
	LastRunAt     int64    `json:"last_run_at"`
	LastRunStatus string   `json:"last_run_status"`
	TotalRuns     int64    `json:"total_runs"`
	TotalFailures int64    `json:"total_failures"`
}
type ScheduleOptions struct {
	Cron    string   `json:"cron"`
	Command []string `json:"command"`
	Folder  string   `json:"folder,omitempty"`
}
type ScheduleUpdate struct {
	Cron    *string   `json:"cron,omitempty"`
	Command *[]string `json:"command,omitempty"`
	Folder  *string   `json:"folder,omitempty"`
}

func (c *Client) CreateSchedule(ctx context.Context, ref sandbox.SandboxRef, opts ScheduleOptions) (Schedule, error) {
	target := (route{}).RejectIf(strings.TrimSpace(opts.Cron) == "", "validate Upstash cron", "").
		Check(sandbox.ValidateCommand(sandbox.Command{Argv: opts.Command, Dir: opts.Folder}))
	return boxValue[Schedule](c, ctx, http.MethodPost, boxRoute(ref, target.Err).Append("/schedules"), struct {
		Type string `json:"type"`
		ScheduleOptions
	}{"exec", opts})
}
func (c *Client) ListSchedules(ctx context.Context, ref sandbox.SandboxRef) ([]Schedule, error) {
	schedules, err := boxValue[[]Schedule](c, ctx, http.MethodGet, boxRoute(ref).Append("/schedules"), nil)
	if err != nil {
		return nil, err
	}
	commands := schedules[:0]
	for _, schedule := range schedules {
		if schedule.Type == "exec" {
			commands = append(commands, schedule)
		}
	}
	return commands, nil
}
func (c *Client) GetSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) (Schedule, error) {
	schedule, err := boxValue[Schedule](c, ctx, http.MethodGet, scheduleRoute(ref, id), nil)
	if err != nil {
		return schedule, err
	}
	if schedule.Type != "exec" {
		return Schedule{}, &sandbox.Error{Op: "inspect Upstash command schedule", Kind: sandbox.ErrUnsupported, Outcome: sandbox.NotDispatched}
	}
	return schedule, nil
}
func (c *Client) UpdateSchedule(ctx context.Context, ref sandbox.SandboxRef, id string, update ScheduleUpdate) (Schedule, error) {
	target := c.execScheduleRoute(ctx, ref, id)
	return boxValue[Schedule](c, ctx, http.MethodPatch, target, update)
}
func (c *Client) PauseSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodPost, "/pause")
}
func (c *Client) ResumeSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodPost, "/resume")
}
func (c *Client) DeleteSchedule(ctx context.Context, ref sandbox.SandboxRef, id string) error {
	return c.mutateSchedule(ctx, ref, id, http.MethodDelete, "")
}
func (c *Client) mutateSchedule(ctx context.Context, ref sandbox.SandboxRef, id, method, suffix string) error {
	target := c.execScheduleRoute(ctx, ref, id).Append(suffix)
	return c.doJSON(ctx, method, target, nil, nil)
}
func (c *Client) execScheduleRoute(ctx context.Context, ref sandbox.SandboxRef, id string) route {
	_, err := c.GetSchedule(ctx, ref, id)
	return scheduleRoute(ref, id).Check(err)
}
func scheduleRoute(ref sandbox.SandboxRef, id string) route {
	target := (route{}).RejectIf(!httpwire.ValidSegment(id), "validate Upstash schedule ID", "")
	return boxRoute(ref, target.Err).Append("/schedules/" + pathID(id))
}

func TestCommandSchedules(t *testing.T) {
	const path = "/v2/box/box_1/schedules"
	const command = `{"id":"job","type":"exec"}`
	const other = `{"id":"other","type":"http"}`
	lookup := conformance.Exchange{Request: "GET " + path + "/job", Response: command}
	client := boxRoutes(t,
		conformance.Exchange{Request: "POST " + path, JSON: `{"type":"exec","cron":"*/5 * * * *","command":["go","test","./..."]}`, Response: command},
		conformance.Exchange{Request: "GET " + path, Response: "[" + other + "," + command + "]"},
		lookup, conformance.Exchange{Request: "PATCH " + path + "/job", JSON: `{"cron":"0 * * * *"}`, Response: command},
		lookup, conformance.Exchange{Request: "POST " + path + "/job/pause", Status: http.StatusNoContent},
		lookup, conformance.Exchange{Request: "POST " + path + "/job/resume", Status: http.StatusNoContent},
		lookup, conformance.Exchange{Request: "DELETE " + path + "/job", Status: http.StatusNoContent},
		conformance.Exchange{Request: "GET " + path + "/other", Response: other},
	)
	ctx := t.Context()
	job, err := client.CreateSchedule(ctx, ref(), ScheduleOptions{Cron: "*/5 * * * *", Command: []string{"go", "test", "./..."}})
	require.NoError(t, err)
	require.Equal(t, "job", job.ID)
	jobs, err := client.ListSchedules(ctx, ref())
	require.NoError(t, err)
	require.Equal(t, []Schedule{job}, jobs)
	_, err = client.UpdateSchedule(ctx, ref(), job.ID, ScheduleUpdate{Cron: new("0 * * * *")})
	require.NoError(t, err)
	require.NoError(t, client.PauseSchedule(ctx, ref(), job.ID))
	require.NoError(t, client.ResumeSchedule(ctx, ref(), job.ID))
	require.NoError(t, client.DeleteSchedule(ctx, ref(), job.ID))
	require.ErrorIs(t, client.DeleteSchedule(ctx, ref(), "other"), sandbox.ErrUnsupported)
}

// Compile only. Running these examples would mutate a real box.
func upstashExample() (context.Context, *Client, sandbox.SandboxRef) {
	client := demo.ValueOrExit(New(Config{APIKey: os.Getenv("UPSTASH_BOX_API_KEY"), BaseURL: os.Getenv("UPSTASH_BOX_BASE_URL")}))
	return context.Background(), client, sandbox.SandboxRef{Provider: Provider, ID: "example-box"}
}

func Example_upstash_schedules() {
	ctx, c, ref := upstashExample()
	schedule := demo.ValueOrExit(c.CreateSchedule(ctx, ref, ScheduleOptions{
		Cron: "*/5 * * * *", Command: []string{"go", "test", "./..."},
	}))
	_ = demo.ValueOrExit(c.ListSchedules(ctx, ref))
	_ = demo.ValueOrExit(c.GetSchedule(ctx, ref, schedule.ID))
	_ = demo.ValueOrExit(c.UpdateSchedule(ctx, ref, schedule.ID, ScheduleUpdate{Cron: new("0 * * * *")}))
	demo.ExitOnError(c.PauseSchedule(ctx, ref, schedule.ID))
	demo.ExitOnError(c.ResumeSchedule(ctx, ref, schedule.ID))
	demo.ExitOnError(c.DeleteSchedule(ctx, ref, schedule.ID))
}

func Example_upstash_browserAndGit() {
	ctx, c, ref := upstashExample()
	tab := demo.ValueOrExit(c.CreateBrowserTab(ctx, ref, "https://example.com", BrowserTabOptions{}))
	_ = demo.ValueOrExit(c.ListBrowserTabs(ctx, ref))
	_ = demo.ValueOrExit(c.NavigateBrowserTab(ctx, ref, tab.ID, "https://example.com/docs"))
	_ = demo.ValueOrExit(c.BrowserTabContent(ctx, ref, tab.ID))
	_ = demo.ValueOrExit(c.ScreenshotBrowserTab(ctx, ref, tab.ID, BrowserScreenshotOptions{}))
	_ = demo.ValueOrExit(c.ScreenshotBrowserTabBase64(ctx, ref, tab.ID, BrowserScreenshotOptions{FullPage: true}))
	_ = demo.ValueOrExit(c.BrowserCDPURL(ctx, ref))
	_ = demo.ValueOrExit(c.BrowserScreencastURL(ctx, ref, tab.ID))
	demo.ExitOnError(c.CloseBrowserTab(ctx, ref, tab.ID))

	demo.ExitOnError(c.GitClone(ctx, ref, GitCloneOptions{Repo: "owner/repo"}))
	_ = demo.ValueOrExit(c.GitDiff(ctx, ref, "app"))
	_ = demo.ValueOrExit(c.GitStatus(ctx, ref, "app"))
	_ = demo.ValueOrExit(c.GitCommit(ctx, ref, GitCommitOptions{Message: "change"}))
	_ = demo.ValueOrExit(c.GitUpdateConfig(ctx, ref, GitConfigUpdate{UserName: "Example"}))
	demo.ExitOnError(c.GitPush(ctx, ref, "main", "app"))
	_ = demo.ValueOrExit(c.GitCreatePR(ctx, ref, GitPROptions{Title: "Change"}))
	_ = demo.ValueOrExit(c.GitCreateIssue(ctx, ref, GitIssueOptions{Title: "Issue"}))
	_ = demo.ValueOrExit(c.GitExec(ctx, ref, []string{"status"}, "app"))
	demo.ExitOnError(c.GitCheckout(ctx, ref, GitCheckoutOptions{Branch: "main"}))
}

type PreviewOptions struct {
	Port        uint16 `json:"port"`
	BearerToken *bool  `json:"bearer_token,omitempty"`
	BasicAuth   *bool  `json:"basic_auth,omitempty"`
}
type Preview struct {
	URL      string `json:"url"`
	Port     uint16 `json:"port"`
	Token    string `json:"token,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}
type PreviewInfo struct {
	ID          string `json:"id"`
	Port        uint16 `json:"port"`
	URL         string `json:"url"`
	CreatedAt   int64  `json:"created_at"`
	BasicAuth   bool   `json:"basic_auth"`
	BearerToken bool   `json:"bearer_token"`
}

func (c *Client) CreatePreview(ctx context.Context, ref sandbox.SandboxRef, opts PreviewOptions) (Preview, error) {
	return boxValue[Preview](c, ctx, http.MethodPost, previewRoute(ref, opts.Port), opts)
}
func (c *Client) ListPreviews(ctx context.Context, ref sandbox.SandboxRef) ([]PreviewInfo, error) {
	response, err := boxValue[struct {
		Previews []PreviewInfo `json:"previews"`
	}](c, ctx, http.MethodGet, boxRoute(ref).Append("/preview"), nil)
	return response.Previews, err
}
func (c *Client) DeletePreview(ctx context.Context, ref sandbox.SandboxRef, port uint16) error {
	return c.doJSON(ctx, http.MethodDelete, previewRoute(ref, port).Append("/"+strconv.Itoa(int(port))), nil, nil)
}
func previewRoute(ref sandbox.SandboxRef, port uint16) route {
	check := (route{}).RejectIf(port == 0, "validate Upstash preview port", "")
	return boxRoute(ref, check.Err).Append("/preview")
}

func Example_upstash_previews() {
	ctx, c, ref := upstashExample()
	_ = demo.ValueOrExit(c.CreatePreview(ctx, ref, PreviewOptions{Port: 8080}))
	_ = demo.ValueOrExit(c.ListPreviews(ctx, ref))
	demo.ExitOnError(c.DeletePreview(ctx, ref, 8080))
}

func TestBoxList(t *testing.T) {
	for name, tc := range map[string]struct {
		response string
		kind     error
	}{
		"running":      {`[{"id":"box_1","name":"worker","status":"running"}]`, nil},
		"no identity":  {`[{"id":"ok"},{}]`, sandbox.ErrTemporary},
		"invalid body": {"{", sandbox.ErrTemporary},
	} {
		t.Run(name, func(t *testing.T) {
			c := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box?label=test", Response: tc.response})
			boxes, err := c.ListBoxes(t.Context(), "test")
			assert.ErrorIs(t, err, tc.kind)
			if tc.kind != nil {
				assert.Nil(t, boxes)
				return
			}
			assert.Equal(t, []BoxInfo{{Ref: ref(), Status: sandbox.Status{State: sandbox.Running, Native: "running"}}}, boxes)
		})
	}
	c := boxRoutes(t, conformance.Exchange{Request: "GET /v2/box/chat", Response: `{"name":"other"}`})
	_, err := c.ResolveName(t.Context(), "chat")
	assert.ErrorIs(t, err, sandbox.ErrStale)
	for _, bad := range []string{" ", "../bad"} {
		_, err = c.ResolveName(t.Context(), bad)
		assert.ErrorIs(t, err, sandbox.ErrInvalid)
	}
}

func TestBoxFiles(t *testing.T) {
	const folder = "/workspace/home/tmp"
	ctx := t.Context()
	c := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/files/mkdir", JSON: `{"path":"/workspace/home/tmp","parents":true}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/files/list", Response: `{"files":[]}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/files/list?folder=%2Fworkspace%2Fhome%2Ftmp", Response: `{"files":[{"name":"test","size":2}]}`},
		conformance.Exchange{Request: "GET /v2/box/box_1/files/stat?follow=true&path=%2Ftmp%2Ftest", Response: `{"type":"file","size":2}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/files/rename", JSON: `{"from":"/tmp/test","to":"/tmp/out"}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/files/remove", JSON: `{"path":"/workspace/home/tmp","recursive":true}`})
	require.NoError(t, c.Mkdir(ctx, ref(), "tmp", true))
	files, err := c.ListFiles(ctx, ref(), "")
	require.NoError(t, err)
	assert.Empty(t, files)
	files, err = c.ListFiles(ctx, ref(), "tmp")
	require.NoError(t, err)
	assert.Equal(t, []FileEntry{{Name: "test", Size: 2}}, files)
	info, err := c.StatFile(ctx, ref(), "/tmp/test", true)
	require.NoError(t, err)
	assert.Equal(t, FileStat{Type: "file", Size: 2}, info)
	assert.NoError(t, c.RenameFile(ctx, ref(), "/tmp/test", "/tmp/out"))
	assert.NoError(t, c.RemoveFile(ctx, ref(), folder, true))
	_, err = c.ListFiles(ctx, ref(), "bad\x00")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}

func TestBoxPolicy(t *testing.T) {
	const host = "example.com"
	const deny = "deny-all"
	ctx := t.Context()
	c := boxRoutes(t,
		conformance.Exchange{Request: "POST /v2/box/box_1/pause"},
		conformance.Exchange{Request: "PUT /v2/box/box_1/config/network-policy", JSON: `{"mode":"custom","allowed_domains":["example.com"],"allowed_cidrs":null,"denied_cidrs":null}`},
		conformance.Exchange{Request: "POST /v2/box/box_1/resume"})
	require.NoError(t, c.Pause(ctx, ref()))
	assert.NoError(t, c.UpdateNetworkPolicy(ctx, ref(), NetworkPolicy{Mode: "custom", AllowedDomains: []string{host}}))
	assert.NoError(t, c.ResumeSandbox(ctx, ref()))
	for name, policy := range map[string]NetworkPolicy{
		"invalid mode": {Mode: "unknown"},
		"domain":       {Mode: deny, AllowedDomains: []string{host}},
		"range":        {Mode: deny, AllowedCIDRs: []string{"10.0.0.0/8"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, c.UpdateNetworkPolicy(t.Context(), ref(), policy), sandbox.ErrInvalid)
		})
	}
}
