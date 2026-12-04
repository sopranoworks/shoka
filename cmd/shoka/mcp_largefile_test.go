package main

// A file larger than an MCP request may be (4 MiB), which the upload route allows: the tools
// that take no content of that size read it, change it and move it whole.

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPLargeFile_EveryFileToolServesAFileAboveTheRequestCap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPLargeFile_EveryFileToolServesAFileAboveTheRequestCap")()
	cs, s, _ := resultsSession(t)
	ctx := context.Background()
	var b strings.Builder
	b.WriteString("HEAD-MARK\n")
	for b.Len() < 12<<20 {
		b.WriteString("a line of an ordinary document, repeated to make it large\n")
	}
	large := b.String()
	_, err := s.Write(ctx, "", surfaceNS, surfaceProj, "large.md", large, nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	history, err := s.GetHistory(context.Background(), surfaceNS, surfaceProj, "large.md", 1)
	require.NoError(t, err)

	says := func(name string, a map[string]any) *mcp.CallToolResult {
		res := call(t, cs, name, args(a))
		text := resultText(res)
		if len(text) > 300 {
			text = text[:300] + "…"
		}
		assert.False(t, res.IsError, "%s: %s", name, text)
		return res
	}
	holds := func(path, want string) {
		got, err := s.ReadFile(surfaceNS, surfaceProj, path)
		require.NoError(t, err)
		assert.True(t, got == want, "%s holds %d bytes, want %d", path, len(got), len(want))
	}
	assert.True(t, strings.Contains(resultText(says("read_file", map[string]any{"path": "large.md"})), large), "read_file")
	says("read_summary", map[string]any{"path": "large.md"})
	assert.True(t, strings.Contains(resultText(says("read_file_at_version", map[string]any{"path": "large.md", "commit_hash": history[0].Hash})), large), "read_file_at_version")
	says("patch_file", map[string]any{"path": "large.md", "old_string": "HEAD-MARK", "new_string": "PATCHED"})
	patched := "PATCHED" + strings.TrimPrefix(large, "HEAD-MARK")
	holds("large.md", patched)
	says("append_to_file", map[string]any{"path": "large.md", "content": "TAIL\n"})
	holds("large.md", patched+"TAIL\n")
	says("move_file", map[string]any{"source_path": "large.md", "target_path": "moved.md"})
	holds("moved.md", patched+"TAIL\n")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	says("get_history", map[string]any{"path": "moved.md"})
	says("delete_file", map[string]any{"path": "moved.md"})
	says("list_deleted", nil)
}
