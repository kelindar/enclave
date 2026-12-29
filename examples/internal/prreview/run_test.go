package prreview

import (
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/cloudflare"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestRunThroughOfflineBridge(t *testing.T) {
	const sandboxURL = "/v1/sandboxes/pr-sandbox"
	const exit = "{\"type\":\"exit\",\"result\":{\"exit_code\":0}}\n"
	const testEnvironment = `"dir":"/tmp/enclave-pr","env":{"GOPROXY":"off","GOWORK":"off"}`
	capabilities := conformance.Exchange{Request: "GET /v1/capabilities", Response: `{"version":1}`}
	coverage := base64.StdEncoding.EncodeToString([]byte("total:\t(statements)\t92.9%\n"))
	client, err := cloudflare.New(cloudflare.Config{
		Endpoint: "https://bridge.example",
		HTTPClient: &http.Client{Transport: conformance.HTTP(t, nil,
			capabilities,
			conformance.Exchange{Request: "PUT " + sandboxURL, JSON: `{}`, Status: http.StatusNoContent},
			conformance.Exchange{Request: "GET " + sandboxURL, Response: `{"state":"running"}`},
			capabilities,
			conformance.Exchange{Request: "PUT " + sandboxURL + "/files?path=%2Ftmp%2Fenclave-pr.tar.gz", Status: http.StatusNoContent, Check: func(req *http.Request) {
				data, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, "commit archive", string(data))
			}},
			capabilities,
			conformance.Exchange{Request: "POST " + sandboxURL + "/exec", Response: "{\"type\":\"stdout\",\"data\":\"Z28tbW9kdWxlCg==\"}\n" + exit},
			capabilities,
			conformance.Exchange{Request: "POST " + sandboxURL + "/exec", Response: exit,
				JSON: `{"argv":["go","test","-count=1","-timeout=2m","-coverprofile=/tmp/enclave-pr.cover","./..."],` + testEnvironment + `}`},
			capabilities,
			conformance.Exchange{Request: "POST " + sandboxURL + "/exec",
				Response: `{"type":"stdout","data":"` + coverage + `"}` + "\n" + exit},
			capabilities,
			conformance.Exchange{Request: "DELETE " + sandboxURL, Status: http.StatusNoContent},
		)},
	})
	require.NoError(t, err)
	sha := strings.Repeat("a", 40)
	gh := newGitHub("")
	gh.client.Transport = conformance.HTTP(t, nil,
		conformance.Exchange{Request: "GET /repos/owner/project/pulls/12", Response: `{"head":{"sha":"` + sha + `","repo":{"full_name":"fork/project"}}}`},
		conformance.Exchange{Request: "GET /repos/fork/project/tarball/" + sha, Response: "commit archive"},
	)
	result, err := run(Sandbox{Provider: driver.Configure(client, nil, nil), RecoveryInput: "pr-sandbox", Offline: true}, gh, pullRequest{repo: "owner/project", number: "12"}, false, gh.archive)
	require.NoError(t, err)
	require.Equal(t, report{coverage: "92.9%"}, result)
}
