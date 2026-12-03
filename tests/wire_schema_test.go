package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wireStart boots an in-process MCP server over the real Streamable HTTP
// transport (auth disabled) with the file/project/discovery tools registered, and
// connects a real MCP client. This exercises the actual wire-level
// argument-schema validation — the layer the handler-direct unit tests bypass,
// which is how a defect (optional fields wrongly required) shipped undetected.
func wireStart(t *testing.T) (*mcp.ClientSession, func()) {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)

	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-wire-test", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "create_project"}, tools.TextOnly(tools.ErrorScrubber(""), tools.CreateProjectHandler(s), tools.RenderCreateProject))
	mcp.AddTool(srv, &mcp.Tool{Name: "read_file"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ReadFileHandler(s), tools.RenderReadFile))
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file"}, tools.TextOnly(tools.ErrorScrubber(""), tools.WriteFileHandler(s), tools.RenderWriteFile))
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_file"}, tools.TextOnly(tools.ErrorScrubber(""), tools.DeleteFileHandler(s), tools.RenderDeleteFile))
	mcp.AddTool(srv, &mcp.Tool{Name: "list_files"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ListFilesHandler(s), tools.RenderListFiles))
	mcp.AddTool(srv, &mcp.Tool{Name: "get_history"}, tools.TextOnly(tools.ErrorScrubber(""), tools.GetHistoryHandler(s), tools.RenderGetHistory))
	mcp.AddTool(srv, &mcp.Tool{Name: "read_summary"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ReadSummaryHandler(s), tools.RenderReadSummary))
	mcp.AddTool(srv, &mcp.Tool{Name: "list_files_since"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ListFilesSinceHandler(s), tools.RenderListFilesSince))
	mcp.AddTool(srv, &mcp.Tool{Name: "search_files"}, tools.TextOnly(tools.ErrorScrubber(""), tools.SearchFilesHandler(s), tools.RenderSearchFiles))

	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return srv }, nil)
	httpSrv := httptest.NewServer(h)

	cli := mcp.NewClient(&mcp.Implementation{Name: "wire-test-client", Version: "0.0.0"}, nil)
	sess, err := cli.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: httpSrv.URL}, nil)
	require.NoError(t, err)

	return sess, func() { sess.Close(); httpSrv.Close(); s.Close() }
}

func wireCall(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err, "transport-level call %s", name)
	return res
}

func wireText(res *mcp.CallToolResult) string {
	out := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out += tc.Text
		}
	}
	return out
}

// TestWireSchema_OptionalFieldsMayBeOmitted is the regression fixture: every
// field documented as optional must be omittable over the wire. If any silently
// becomes required again, the corresponding sub-assertion fails.
func TestWireSchema_OptionalFieldsMayBeOmitted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWireSchema_OptionalFieldsMayBeOmitted")()
	sess, cleanup := wireStart(t)
	defer cleanup()

	// create_project without namespace -> default namespace.
	r := wireCall(t, sess, "create_project", map[string]any{"project_name": "p"})
	assert.False(t, r.IsError, "create_project (omit namespace): %s", wireText(r))

	// write_file without namespace AND without if_match.
	r = wireCall(t, sess, "write_file", map[string]any{"project_name": "p", "path": "a.md", "content": "hello world"})
	assert.False(t, r.IsError, "write_file (omit namespace + if_match): %s", wireText(r))

	// read_file without namespace; capture etag for the locking checks.
	r = wireCall(t, sess, "read_file", map[string]any{"project_name": "p", "path": "a.md"})
	assert.False(t, r.IsError, "read_file (omit namespace): %s", wireText(r))
	require.Nil(t, r.StructuredContent, "no tool sends structuredContent")
	etag, _ := readFileParts(t, wireText(r))
	require.NotEmpty(t, etag, "read_file should report an etag")

	// write_file WITH a correct if_match still works (present-field path).
	r = wireCall(t, sess, "write_file", map[string]any{"project_name": "p", "path": "a.md", "content": "v2", "if_match": etag})
	assert.False(t, r.IsError, "write_file (correct if_match): %s", wireText(r))

	// write_file WITH a stale if_match still conflicts (locking preserved).
	r = wireCall(t, sess, "write_file", map[string]any{"project_name": "p", "path": "a.md", "content": "v3", "if_match": "0000000000000000000000000000000000000000000000000000000000000000"})
	assert.True(t, r.IsError, "write_file (stale if_match) must still conflict")

	// delete_file without if_match.
	r = wireCall(t, sess, "write_file", map[string]any{"project_name": "p", "path": "del.md", "content": "x"})
	require.False(t, r.IsError, "setup write for delete: %s", wireText(r))
	r = wireCall(t, sess, "delete_file", map[string]any{"project_name": "p", "path": "del.md"})
	assert.False(t, r.IsError, "delete_file (omit if_match): %s", wireText(r))

	// list_files without include_summaries.
	r = wireCall(t, sess, "list_files", map[string]any{"project_name": "p"})
	assert.False(t, r.IsError, "list_files (omit includes): %s", wireText(r))
	// list_files WITH include_summaries=true still works (present-field path).
	r = wireCall(t, sess, "list_files", map[string]any{"project_name": "p", "include_summaries": true})
	assert.False(t, r.IsError, "list_files (include_summaries=true): %s", wireText(r))

	// get_history without since.
	r = wireCall(t, sess, "get_history", map[string]any{"project_name": "p"})
	assert.False(t, r.IsError, "get_history (omit since): %s", wireText(r))

	// read_summary without namespace.
	r = wireCall(t, sess, "read_summary", map[string]any{"project_name": "p", "path": "a.md"})
	assert.False(t, r.IsError, "read_summary (omit namespace): %s", wireText(r))

	// search_files without namespace AND without search_in.
	r = wireCall(t, sess, "search_files", map[string]any{"project_name": "p", "query": "hello"})
	assert.False(t, r.IsError, "search_files (omit namespace + search_in): %s", wireText(r))

	// list_files_since without namespace (since is genuinely required, so provide it).
	r = wireCall(t, sess, "list_files_since", map[string]any{"project_name": "p", "since": "1970-01-01T00:00:00Z"})
	assert.False(t, r.IsError, "list_files_since (omit namespace): %s", wireText(r))
}
