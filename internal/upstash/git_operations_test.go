package upstash

import (
	"net/http"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
