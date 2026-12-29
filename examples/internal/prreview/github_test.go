package prreview

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/require"
)

func TestArchiveRedirect(t *testing.T) {
	gh := newGitHub("test-token")
	head := pullHead{repo: "fork/project", sha: strings.Repeat("a", 40)}
	archivePath := "/fork/project/tar.gz/" + head.sha
	gh.client.Transport = conformance.HTTP(t, nil,
		conformance.Exchange{
			Request:         "GET /repos/fork/project/tarball/" + head.sha,
			Status:          http.StatusFound,
			ResponseHeaders: http.Header{"Location": {"https://codeload.github.com" + archivePath}},
			Check: func(req *http.Request) {
				require.Equal(t, "api.github.com", req.URL.Host)
				require.Equal(t, "Bearer test-token", req.Header.Get("Authorization"))
			},
		},
		conformance.Exchange{Request: "GET " + archivePath, Response: "archive data", Check: func(req *http.Request) {
			require.Equal(t, "codeload.github.com", req.URL.Host)
			require.Empty(t, req.Header.Get("Authorization"))
		}},
	)
	body, err := gh.archive(t.Context(), head)
	require.NoError(t, err)
	defer body.Close()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "archive data", string(data))
}

func TestPublish(t *testing.T) {
	const testedSHA = "7c40a065a666f02a014584fae291b3860126f6ae"
	pr, err := parsePullURL("https://github.com/owner/project/pull/12")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, head string
		wantPost   bool
	}{
		{name: "current head", head: testedSHA, wantPost: true},
		{name: "changed head", head: strings.Repeat("a", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := []conformance.Exchange{{Request: "GET /repos/owner/project/pulls/12", Response: `{"head":{"sha":"` + tc.head + `","repo":{"full_name":"fork/project"}}}`}}
			if tc.wantPost {
				replies = append(replies, conformance.Exchange{
					Request: "POST /repos/owner/project/pulls/12/reviews", JSON: `{"commit_id":"` + testedSHA + `","event":"COMMENT","body":"Tests passed"}`,
					Response: `{"id":42}`,
				})
			}
			gh := newGitHub("test-token")
			gh.client.Transport = conformance.HTTP(t, http.Header{"Authorization": {"Bearer test-token"}}, replies...)
			id, err := gh.publish(t.Context(), pr, testedSHA, "Tests passed")
			if (tc.wantPost && (id != 42 || err != nil)) || (!tc.wantPost && err == nil) {
				t.Fatalf("review ID = %d, error = %v", id, err)
			}
		})
	}
}
