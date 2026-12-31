package conformance_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	"github.com/stretchr/testify/require"
)

func TestGatewayRejections(t *testing.T) {
	const model = "/v1/chat/completions"
	const invalidModel = "invalid model request"
	const tools = "/mcp"
	g := new(conformance.EinoGateway)
	h := g.Handler()
	for _, tc := range []struct{ path, body, key, want string }{
		{tools, "{}", "", "invalid MCP token"},
		{tools, `{"method":"tools/call"}`, "fixture-mcp-2", "stale MCP token"},
		{model, "{", "", invalidModel},
		{model, `{"messages":[{}]}`, "", invalidModel},
		{model, `{"model":"fixture"}`, "", invalidModel},
		{model, `{"model":"fixture","messages":[{"role":"user","content":"unexpected"}]}`, "", "unexpected turn"},
		{model, `{"model":"fixture","messages":[{"role":"user","content":"turn 2"}]}`, "", "missing caller history"},
		{model, `{"model":"fixture","messages":[{"role":"assistant"}]}`, "", "invalid model token"},
		{model, `{"model":"fixture","messages":[{"role":"assistant"}]}`, "fixture-model-1", ""},
	} {
		t.Run(tc.want, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.key != "" {
				r.Header.Set("Authorization", "Bearer "+tc.key)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			require.Equal(t, tc.want, strings.TrimSpace(w.Body.String()))
		})
	}
	r := httptest.NewRequest(http.MethodPost, tools, iotest.ErrReader(http.ErrAbortHandler))
	r.Header.Set("Authorization", "Bearer fixture-mcp-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, http.StatusBadRequest, w.Code)
	g.CustomHeaders = true
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestGatewayHistory(t *testing.T) {
	g := &conformance.EinoGateway{LocalTool: true}
	h := g.Handler()
	for _, tc := range []struct{ body, want string }{
		{`{"role":"user","content":"turn 3 fixture-value-2"}`, "local_"},
		{`{"role":"assistant","content":"local-ok"}`, ""},
		{`{"role":"tool","content":"mismatch"}`, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"fixture","messages":[{"role":"assistant","content":"fixture-value-2"},`+tc.body+`]}`))
		r.Header.Set("Authorization", "Bearer fixture-model-2")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, 200, w.Code)
		if tc.want == "" {
			require.Empty(t, w.Body.String())
		} else {
			require.Contains(t, w.Body.String(), tc.want)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{"))
	r.Header.Set("Authorization", "Bearer fixture-mcp-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	require.NotEqual(t, http.StatusUnauthorized, w.Code)
}
