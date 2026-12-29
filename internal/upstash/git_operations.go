package upstash

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/httpwire"
)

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
