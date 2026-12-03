package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the `context.WithTimeout` around a live MCP session is a HANG bound on a real
// HTTP round trip to a server in another process. The slowest such round trip ever measured
// on this machine is 35.363ms (2026-09-11, 51 trips through pkg/testspan's Trip spans; the
// same measurement derives internal/config's defaultShutdownGrace). Every budget here is
// three to four orders of magnitude above it, so it cannot be reached by a slow server, only
// by one that stopped answering.
//
// DERIVED — the settle sleeps (20ms, 50ms, 100ms) exist where the thing being waited for
// announces nothing, and their floor is testspan.InProcessLatency (81µs, the worst goroutine
// start-to-run measured here under -race): fifty milliseconds is 617 times it.
//
// DERIVED — the sub-second net.DialTimeout is a bound on a LOOPBACK connect, not on a
// server: a connect to 127.0.0.1 completes in microseconds or is refused immediately, so
// 100–200ms is three orders of magnitude of headroom and a longer value would only make a
// port probe slower to say "nothing is there".

// Live proof of the four enablement cells (§2.2 of the design / §6.4 of the
// implementation directive), against the REAL Shoka binary. The librarian and the
// classifier are now INDEPENDENT capabilities, so all four combinations must start
// correctly and expose exactly the right surface — including the cell that was
// previously impossible: librarian OFF + classifier ON (semantic search without
// ask_the_librarian).
//
// A local stub serves the OpenAI-compatible embedding endpoint, so a DECLARED
// capability's startup probe genuinely passes (no cloud, no cost). It also answers the
// chat endpoint, which no capability probes any more: ask_the_librarian needs no chat
// backend (cmd/shoka/startup_probe.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// stubBackend answers /v1/embeddings well enough for the startup probe and for a real
// hybrid search, and /v1/chat/completions, which no declared capability's startup probe calls now.
func stubBackend(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "stub", "object": "chat.completion", "model": "stub-chat",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "ok"},
			}},
		})
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "model": "stub-embed",
			"data": []any{map[string]any{
				"object": "embedding", "index": 0,
				"embedding": []float64{0.1, 0.2, 0.3, 0.4},
			}},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// writeMatrixConfig writes a config for one cell of the matrix.
func writeMatrixConfig(t *testing.T, baseDir string, httpPort, mcpPort int, backend string, librarianOn, classifierOn bool) string {
	t.Helper()
	librarianModel := ""
	if librarianOn {
		librarianModel = "  model: \"stub-chat\"\n"
	}
	classifier := ""
	if classifierOn {
		classifier = "  embedding:\n    enabled: true\n    embedding_model: \"stub-embed\"\n"
	}
	httpPort, mcpPort = listenPort(httpPort), listenPort(mcpPort)
	cfg := fmt.Sprintf(`server:
  http:
    listen: "127.0.0.1:%d"
  mcp:
    plain:
      listen: "127.0.0.1:%d"
  auth:
    enabled: false
  log:
    level: "info"
    format: "text"
storage:
  base_dir: %q
librarian:
  enabled: %t
  provider: "openai"
  base_url: %q
%s%s`, httpPort, mcpPort, baseDir, librarianOn, backend+"/v1", librarianModel, classifier)
	path := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("writeMatrixConfig: %v", err)
	}
	return path
}

// startMatrixServer boots a cell and returns the MCP endpoint + cleanup.
func startMatrixServer(t *testing.T, backend string, librarianOn, classifierOn bool) (string, func()) {
	t.Helper()
	baseDir := t.TempDir()
	var mcpPort int
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort := anyPort
		mcpPort = anyPort
		cfgPath := writeMatrixConfig(t, baseDir, httpPort, mcpPort, backend, librarianOn, classifierOn)
		logPath := filepath.Join(t.TempDir(), "server.log")
		return liveLaunch{cfgPath: cfgPath, logPath: logPath, binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
	})
	return mcpEndpoint(mcpPort), cleanup
}

func mcpConnect(t *testing.T, url string) (*mcp.ClientSession, context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	client := mcp.NewClient(&mcp.Implementation{Name: "matrix-test", Version: "0.0.1"}, nil)
	// Every MCP round trip this cell makes is recorded: request written -> first byte ->
	// last byte. The span carries the method and the path and never the host, so nothing
	// an endpoint is addressed by reaches the record.
	httpc := &http.Client{Transport: testspan.Transport(t, "mcp", nil)}
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpc}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect: %v", err)
	}
	return sess, ctx, func() { sess.Close(); cancel() }
}

func toolNames(t *testing.T, ctx context.Context, sess *mcp.ClientSession) map[string]bool {
	t.Helper()
	lt, err := sess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make(map[string]bool, len(lt.Tools))
	for _, tl := range lt.Tools {
		names[tl.Name] = true
	}
	return names
}

// hybridNotice runs search_files mode:"hybrid" on a seeded project and returns the
// degradation notice. The precise signal for the CLASSIFIER GATE is whether that
// notice says semantic search is "not configured" (the VectorConfigured() gate) —
// not the Degraded flag alone, which is also set transiently while a freshly
// written project's index is still building.
func hybridNotice(t *testing.T, ctx context.Context, sess *mcp.ClientSession) string {
	t.Helper()
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.IsError {
			t.Fatalf("%s returned IsError: %+v", name, res.Content)
		}
		return res
	}
	call("create_project", map[string]any{"namespace": "ns", "project_name": "proj"})
	call("write_file", map[string]any{
		"namespace": "ns", "project_name": "proj", "path": "a.md", "content": "beacon topics here",
	})
	res := call("search_files", map[string]any{
		"namespace": "ns", "project_name": "proj", "query": "beacon", "mode": "hybrid",
	})
	var out struct {
		Degraded bool   `json:"degraded"`
		Notice   string `json:"notice"`
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode search_files output: %v", err)
	}
	return out.Notice
}

// TestEnablementMatrix_AllFourCells: each combination starts and exposes exactly
// the capabilities it declared.
func TestEnablementMatrix_AllFourCells(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "stub-key") // present so probes reach the stub
	backend := stubBackend(t)

	t.Run("librarian on + classifier on", func(t *testing.T) {
		url, cleanup := startMatrixServer(t, backend.URL, true, true)
		defer cleanup()
		testspan.Measure(t, testspan.Assert, "the cell registers ask_the_librarian and semantic search is active", func() {
			sess, ctx, done := mcpConnect(t, url)
			defer done()
			if !toolNames(t, ctx, sess)["ask_the_librarian"] {
				t.Fatal("ask_the_librarian must be registered when the librarian is enabled")
			}
			if n := hybridNotice(t, ctx, sess); strings.Contains(n, "not configured") {
				t.Fatalf("semantic search must be ACTIVE when the classifier is enabled; notice=%q", n)
			}
		})
	})

	t.Run("librarian on + classifier off", func(t *testing.T) {
		url, cleanup := startMatrixServer(t, backend.URL, true, false)
		defer cleanup()
		testspan.Measure(t, testspan.Assert, "the cell registers ask_the_librarian and reports semantic search unconfigured", func() {
			sess, ctx, done := mcpConnect(t, url)
			defer done()
			if !toolNames(t, ctx, sess)["ask_the_librarian"] {
				t.Fatal("ask_the_librarian must be registered")
			}
			if n := hybridNotice(t, ctx, sess); !strings.Contains(n, "not configured") {
				t.Fatalf("hybrid must report semantic search unconfigured when the classifier is off; notice=%q", n)
			}
		})
	})

	// THE NEWLY-POSSIBLE CELL: semantic search without ask_the_librarian.
	t.Run("librarian off + classifier on", func(t *testing.T) {
		url, cleanup := startMatrixServer(t, backend.URL, false, true)
		defer cleanup()
		testspan.Measure(t, testspan.Assert, "the cell omits ask_the_librarian and semantic search is active", func() {
			sess, ctx, done := mcpConnect(t, url)
			defer done()
			names := toolNames(t, ctx, sess)
			if names["ask_the_librarian"] {
				t.Fatal("ask_the_librarian must NOT be registered when the librarian is disabled")
			}
			if !names["search_files"] {
				t.Fatal("search_files must still be available")
			}
			if n := hybridNotice(t, ctx, sess); strings.Contains(n, "not configured") {
				t.Fatalf("semantic search must work WITHOUT the librarian — the cell this change enables; notice=%q", n)
			}
		})
	})

	t.Run("librarian off + classifier off", func(t *testing.T) {
		url, cleanup := startMatrixServer(t, backend.URL, false, false)
		defer cleanup()
		testspan.Measure(t, testspan.Assert, "the cell omits ask_the_librarian and reports semantic search unconfigured", func() {
			sess, ctx, done := mcpConnect(t, url)
			defer done()
			if toolNames(t, ctx, sess)["ask_the_librarian"] {
				t.Fatal("ask_the_librarian must not be registered")
			}
			if n := hybridNotice(t, ctx, sess); !strings.Contains(n, "not configured") {
				t.Fatalf("hybrid must report semantic search unconfigured when neither is on; notice=%q", n)
			}
		})
	})
}
