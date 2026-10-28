package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestUploadRoute_SitsBesideMCPBehindTheListenersAuth: on an MCP listener the upload prefix
// reaches the upload handler and every other path the MCP handler, both only with a
// credential the listener's authenticator accepts. The registered MCP tool set is pinned
// separately (TestMCPSurface_TheRegisteredSetIsExactlyThis) and holds no upload tool.
func TestUploadRoute_SitsBesideMCPBehindTheListenersAuth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUploadRoute_SitsBesideMCPBehindTheListenersAuth")()
	reached := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(name)) })
	}
	authn := auth.New(auth.Config{Enabled: true, Tokens: []string{"good"}})
	srv := httptest.NewServer(authn.Middleware(withUploadRoute(reached("mcp"), reached("upload").ServeHTTP)))
	defer srv.Close()

	do := func(method, path, token string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b := make([]byte, 16)
		n, _ := resp.Body.Read(b)
		return resp.StatusCode, string(b[:n])
	}
	for _, path := range []string{"/upload/ns/proj/a.md", "/mcp"} {
		if code, _ := do(http.MethodPut, path, ""); code != http.StatusUnauthorized {
			t.Errorf("%s with no credential: %d, want 401", path, code)
		}
		if code, _ := do(http.MethodPut, path, "bad"); code != http.StatusUnauthorized {
			t.Errorf("%s with a wrong credential: %d, want 401", path, code)
		}
	}
	if code, body := do(http.MethodPut, "/upload/ns/proj/a.md", "good"); code != http.StatusOK || body != "upload" {
		t.Errorf("upload with the credential: %d %q, want the upload handler", code, body)
	}
	if code, body := do(http.MethodPost, "/mcp", "good"); code != http.StatusOK || body != "mcp" {
		t.Errorf("/mcp with the credential: %d %q, want the MCP handler", code, body)
	}
}
