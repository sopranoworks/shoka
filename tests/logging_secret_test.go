package tests

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/httplog"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncBuffer is a goroutine-safe log sink (the transport serves on background goroutines).
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// bearerRT injects an Authorization header on every request (the SDK's
// StreamableClientTransport has no header field, only a custom http.Client).
type bearerRT struct {
	base  http.RoundTripper
	token string
}

func (rt bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	// Per the http.RoundTripper contract, do not mutate the incoming request;
	// clone it before adding the Authorization header.
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", "Bearer "+rt.token)
	return rt.base.RoundTrip(r2)
}

// TestLogging_NeverLeaksContentOrToken drives a real authenticated Streamable
// HTTP session through the full logging stack (transport middleware + SDK session
// logger + tool wrapper) at DEBUG level and asserts neither secret appears in any
// log.
func TestLogging_NeverLeaksContentOrToken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLogging_NeverLeaksContentOrToken")()
	const (
		token   = "SUPER-SECRET-BEARER-TOKEN-a1b2c3"
		content = "TOP-SECRET-DOCUMENT-BODY-do-not-log-9f3a7c"
	)

	sink := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	defer s.Close()
	s.SetLogger(logger)

	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-secret-test", Version: "0.0.0"}, &mcp.ServerOptions{Logger: logger})
	mcp.AddTool(srv, &mcp.Tool{Name: "create_project"}, tools.LoggedTool(logger, "create_project", tools.TextOnly(tools.ErrorScrubber(""), tools.CreateProjectHandler(s), tools.RenderCreateProject)))
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file"}, tools.LoggedTool(logger, "write_file", tools.TextOnly(tools.ErrorScrubber(""), tools.WriteFileHandler(s), tools.RenderWriteFile)))

	// Production-shaped chain: logging outermost, then auth, then the Streamable
	// HTTP handler.
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return srv }, nil)
	a := auth.New(auth.Config{Enabled: true, Tokens: []string{token}})
	handler := httplog.Middleware(logger)(a.Middleware(mcpHandler))

	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()

	client := &http.Client{Transport: testspan.Transport(t, "mcp", bearerRT{base: http.DefaultTransport, token: token})}
	cli := mcp.NewClient(&mcp.Implementation{Name: "secret-test-client", Version: "0.0.0"}, nil)
	sess, err := cli.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: httpSrv.URL, HTTPClient: client}, nil)
	require.NoError(t, err, "authenticated Streamable HTTP connect must succeed (proves auth+flusher survive logging)")
	defer sess.Close()

	r, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "create_project", Arguments: map[string]any{"project_name": "p"},
	})
	require.NoError(t, err)
	require.False(t, r.IsError, wireText(r))

	r, err = sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "write_file", Arguments: map[string]any{"project_name": "p", "path": "a.md", "content": content},
	})
	require.NoError(t, err)
	require.False(t, r.IsError, wireText(r))

	// Let the background commit finish so its log line is included in the
	// leak check (the commit logs the hash+path, never the content).
	s.WaitForWAL(storage.WALDrainCeiling)

	logs := sink.String()
	require.NotEmpty(t, logs, "expected DEBUG logs to be produced")
	// Sanity: the stack actually logged tool activity.
	assert.Contains(t, logs, "tool call received")
	assert.Contains(t, logs, "write_file")
	// The two assertions that matter:
	assert.NotContains(t, logs, content, "file content must never appear in logs")
	assert.NotContains(t, logs, token, "bearer token must never appear in logs")
}

// TestLogging_TheTextOfEveryReadingToolNeverReachesTheDebugLog drives the reading tools through the
// full logging stack at DEBUG and asserts the document text, which each of them returns in its own
// text form, is in no log line - while the lines that say what happened (the etag, the path, the
// hunk header) are.
func TestLogging_TheTextOfEveryReadingToolNeverReachesTheDebugLog(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLogging_TheTextOfEveryReadingToolNeverReachesTheDebugLog")()
	const secret = "TOP-SECRET-SENTENCE-xk4-never-log-me"

	sink := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	defer s.Close()
	s.SetLogger(logger)

	scrub := tools.ErrorScrubber("")
	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-redact-test", Version: "0.0.0"}, &mcp.ServerOptions{Logger: logger})
	mcp.AddTool(srv, &mcp.Tool{Name: "create_project"}, tools.LoggedTool(logger, "create_project", tools.TextOnly(scrub, tools.CreateProjectHandler(s), tools.RenderCreateProject)))
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file"}, tools.LoggedTool(logger, "write_file", tools.TextOnly(scrub, tools.WriteFileHandler(s), tools.RenderWriteFile)))
	mcp.AddTool(srv, &mcp.Tool{Name: "read_file"}, tools.LoggedTool(logger, "read_file", tools.TextOnly(scrub, tools.ReadFileHandler(s), tools.RenderReadFile)))
	mcp.AddTool(srv, &mcp.Tool{Name: "read_summary"}, tools.LoggedTool(logger, "read_summary", tools.TextOnly(scrub, tools.ReadSummaryHandler(s), tools.RenderReadSummary)))
	mcp.AddTool(srv, &mcp.Tool{Name: "get_history"}, tools.LoggedTool(logger, "get_history", tools.TextOnly(scrub, tools.GetHistoryHandler(s), tools.RenderGetHistory)))
	mcp.AddTool(srv, &mcp.Tool{Name: "read_file_at_version"}, tools.LoggedTool(logger, "read_file_at_version", tools.TextOnly(scrub, tools.ReadFileAtVersionHandler(s), tools.RenderReadFileAtVersion)))
	mcp.AddTool(srv, &mcp.Tool{Name: "get_diff"}, tools.LoggedTool(logger, "get_diff", tools.TextOnly(scrub, tools.GetDiffHandler(s), tools.RenderGetDiff)))
	mcp.AddTool(srv, &mcp.Tool{Name: "search_files"}, tools.LoggedTool(logger, "search_files", tools.TextOnly(scrub, tools.SearchFilesHandler(s), tools.RenderSearchFiles)))

	handler := httplog.Middleware(logger)(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return srv }, nil))
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "redact-test-client", Version: "0.0.0"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: httpSrv.URL}, nil)
	require.NoError(t, err)
	defer sess.Close()

	do := func(name string, args map[string]any) string {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		require.False(t, res.IsError, "%s: %s", name, textOf(res))
		return textOf(res)
	}
	p := map[string]any{"project_name": "p"}
	with := func(extra map[string]any) map[string]any {
		m := map[string]any{"project_name": "p"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	do("create_project", p)
	do("write_file", with(map[string]any{"path": "a.md", "content": "# Title\n\nfirst " + secret + "\n"}))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	do("write_file", with(map[string]any{"path": "a.md", "content": "# Title\n\nsecond " + secret + "\n"}))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	got := []string{
		do("read_file", with(map[string]any{"path": "a.md"})),
		do("read_summary", with(map[string]any{"path": "a.md"})),
		do("search_files", with(map[string]any{"query": "SENTENCE"})),
	}
	hist := do("get_history", with(map[string]any{"path": "a.md"}))
	hs := strings.Split(hist, "\n")
	require.Len(t, hs, 2)
	newer, older := strings.Fields(hs[0])[0], strings.Fields(hs[1])[0]
	got = append(got,
		do("read_file_at_version", with(map[string]any{"path": "a.md", "commit_hash": older})),
		do("get_diff", with(map[string]any{"path": "a.md", "from_hash": older, "to_hash": newer})),
	)
	for i, g := range got {
		assert.Contains(t, g, secret, "result %d must carry the text (the redaction is of the log, not of the result)", i)
	}

	logs := sink.String()
	assert.Contains(t, logs, "mcp response sent", "the stack logged the responses")
	assert.NotContains(t, logs, secret, "document text must never appear in logs")
	// What the log is for survives: the etag line of read_file and the diff's hunk header.
	assert.Contains(t, logs, "etag ")
	assert.Contains(t, logs, "@@ -")
}
