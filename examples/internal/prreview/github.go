package prreview

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	sandbox "github.com/kelindar/enclave"
	"github.com/kelindar/enclave/internal/httpwire"
)

var (
	pullPath = regexp.MustCompile(`^/([A-Za-z0-9-]+)/([A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)/?$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)
	commitID = regexp.MustCompile(`^[a-f0-9]{40}$`)
)

type githubClient struct {
	token  string
	client *http.Client
}

type pullRequest struct {
	repo, number string
}

type pullHead struct {
	repo, sha string
}

func newGitHub(token string) githubClient {
	return githubClient{token: token, client: &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) != 1 || req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "codeload.github.com" || !strings.Contains(via[0].URL.Path, "/tarball/") {
				return http.ErrUseLastResponse
			}
			req.Header.Del("Authorization")
			return nil
		},
	}}
}

func parsePullURL(raw string) (pullRequest, error) {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "https" && u.Host == "github.com" && u.User == nil {
		if m := pullPath.FindStringSubmatch(u.Path); m != nil && m[2] != "." && m[2] != ".." {
			return pullRequest{repo: m[1] + "/" + m[2], number: m[3]}, nil
		}
	}
	return pullRequest{}, errors.New("expected a GitHub pull request URL such as https://github.com/owner/repo/pull/123")
}

func (pr pullRequest) endpoint() string {
	return "/repos/" + pr.repo + "/pulls/" + pr.number
}

func (gh githubClient) head(ctx context.Context, pr pullRequest) (pullHead, error) {
	var data struct {
		Head struct {
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := gh.json(ctx, http.MethodGet, pr.endpoint(), nil, &data); err != nil {
		return pullHead{}, fmt.Errorf("get PR head: %w", err)
	}
	// A deleted fork can leave the commit reachable through the base repo.
	repo := cmp.Or(data.Head.Repo.FullName, pr.repo)
	if !repoName.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") || !commitID.MatchString(data.Head.SHA) {
		return pullHead{}, errors.New("GitHub returned an invalid PR head repository or commit SHA")
	}
	return pullHead{repo: repo, sha: data.Head.SHA}, nil
}

func (gh githubClient) archive(ctx context.Context, head pullHead) (io.ReadCloser, error) {
	body, err := gh.request(ctx, http.MethodGet, "/repos/"+head.repo+"/tarball/"+head.sha, nil)
	if err != nil {
		return nil, fmt.Errorf("download PR head archive: %w", err)
	}
	return body, nil
}

func (gh githubClient) publish(ctx context.Context, pr pullRequest, sha, summary string) (int64, error) {
	latest, err := gh.head(ctx, pr)
	if err != nil {
		return 0, err
	}
	if latest.sha != sha {
		return 0, errors.New("PR head changed during testing; rerun to review the current commit")
	}
	payload := map[string]string{"commit_id": sha, "event": "COMMENT", "body": summary}
	var review struct {
		ID int64 `json:"id"`
	}
	if err := gh.json(ctx, http.MethodPost, pr.endpoint()+"/reviews", payload, &review); err != nil {
		return 0, fmt.Errorf("submit PR review: %w", err)
	}
	return review.ID, nil
}

func (gh githubClient) json(ctx context.Context, method, path string, payload, result any) error {
	input, err := httpwire.JSONBody(payload, "encode GitHub request")
	if err != nil {
		return err
	}
	body, err := gh.request(ctx, method, path, input)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(result)
}

func (gh githubClient) request(ctx context.Context, method, path string, input io.Reader) (io.ReadCloser, error) {
	headers := httpwire.RequestHeaders{
		BearerToken: gh.token, ContentType: httpwire.JSONContentType(input),
		Values: http.Header{"Accept": {"application/vnd.github+json"}, "X-Github-Api-Version": {"2026-03-10"}},
	}
	response, err := httpwire.Send(ctx, gh.client, method, httpwire.Route{Path: "https://api.github.com" + path}, input, headers, httpwire.ResponsePolicy{
		Operation: "GitHub request", ReadFailureOutcome: sandbox.Rejected,
		Rejection: func(_ *http.Request, resp *http.Response) error {
			return fmt.Errorf("GitHub returned HTTP %d (request ID %q)", resp.StatusCode, resp.Header.Get("X-GitHub-Request-Id"))
		},
	})
	if err != nil {
		// A redirect can carry a temporary private archive URL.
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = requestErr.Err
		}
		return nil, err
	}
	return response.Body, nil
}
