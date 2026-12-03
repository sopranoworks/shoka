package main

// The text forms through the real server (setupMCPServer, the function main calls): what an error
// says and does not say, and the commit-hash rules at the wire.

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resultsSession is surfaceSession over a storage whose directory the test knows, so a test can
// look for it in what a tool says.
func resultsSession(t *testing.T) (*mcp.ClientSession, *storage.FSGitStorage, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject(surfaceNS, surfaceProj))
	cfg := &config.Config{}
	cfg.Storage.BaseDir = dir
	srv := setupMCPServer(ctx, cfg, s, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.NewCenter(100))
	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(auth.WithPrincipal(ctx, auth.Principal{}), st, nil)
	require.NoError(t, err)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "results-test", Version: "0"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs, s, dir
}

func args(extra map[string]any) map[string]any {
	a := map[string]any{"namespace": surfaceNS, "project_name": surfaceProj}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

// An error is one line, names no server filesystem path, and says what to do.
func TestMCPResults_ErrorsAreOneLineAndNameNoServerPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPResults_ErrorsAreOneLineAndNameNoServerPath")()
	cs, s, dir := resultsSession(t)
	_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, "a.md", "one\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	cases := []struct {
		tool string
		in   map[string]any
		want string // a phrase the error must hold
	}{
		{"read_file", args(map[string]any{"path": "nope.md"}), "file not found: ns/proj/nope.md"},
		{"read_summary", args(map[string]any{"path": "nope.md"}), "file not found"},
		{"move_file", args(map[string]any{"source_path": "nope.md", "target_path": "x.md"}), ""},
		{"append_to_file", args(map[string]any{"path": "nope.md", "content": "x"}), ""},
		{"read_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": "0123456789ab"}), "no commit starts with 0123456789ab"},
		{"read_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": "0123"}), "at least 12 characters"},
		{"get_diff", args(map[string]any{"path": "a.md", "from_hash": "0123456789ab", "to_hash": "ba9876543210"}), "no commit starts with"},
		{"restore_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": "0123"}), "at least 12 characters"},
		{"restore_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": "0123456789ab"}), "no commit starts with"},
		{"get_history", args(map[string]any{"since": "0123"}), "at least 12 characters"},
		{"list_files_since", args(map[string]any{"since": "0123"}), "at least 12 characters"},
		{"revive_file", args(map[string]any{"path": "a.md", "from_commit": "0123"}), "at least 12 characters"},
		{"copy_file", map[string]any{"source_namespace": surfaceNS, "source_project_name": surfaceProj, "source_path": "nope.md", "namespace": surfaceNS, "project_name": surfaceProj}, ""},
	}
	for _, c := range cases {
		res := call(t, cs, c.tool, c.in)
		text := resultText(res)
		assert.True(t, res.IsError, "%s %v: want an error, got %q", c.tool, c.in, text)
		assert.NotContains(t, text, dir, "%s: the error names the server's data directory: %q", c.tool, text)
		assert.NotContains(t, text, "\n", "%s: an error is one line: %q", c.tool, text)
		assert.NotNil(t, nilIfStructured(res), "%s", c.tool)
		if c.want != "" {
			assert.Contains(t, text, c.want, c.tool)
		}
	}
}

func nilIfStructured(res *mcp.CallToolResult) any {
	if res.StructuredContent != nil {
		return nil
	}
	return struct{}{}
}

var hash12 = regexp.MustCompile(`^[0-9a-f]{12} `)

// Every result prints 12 characters of a hash, and every tool that takes a hash takes the 12.
func TestMCPResults_HashesPrintTwelveAndAPrefixIsAccepted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPResults_HashesPrintTwelveAndAPrefixIsAccepted")()
	cs, s, _ := resultsSession(t)
	for _, body := range []string{"one\n", "two\n", "three\n"} {
		_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, "a.md", body, nil)
		require.NoError(t, err)
		require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	}

	hist := resultText(call(t, cs, "get_history", args(map[string]any{"path": "a.md"})))
	var hs []string
	for _, l := range strings.Split(hist, "\n") {
		require.Regexp(t, hash12, l, "a history row starts with 12 hex characters")
		hs = append(hs, l[:12])
	}
	require.Len(t, hs, 3) // newest first: three, two, one

	// read at a version by 12 characters; by the full 40 (looked up from storage); by 8 is refused
	got := resultText(call(t, cs, "read_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": hs[2]})))
	assert.Equal(t, "one\n", got)
	full, err := s.ResolveCommit(surfaceNS, surfaceProj, hs[2])
	require.NoError(t, err)
	require.Len(t, full, 40)
	assert.Equal(t, "one\n", resultText(call(t, cs, "read_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": full}))))
	res := call(t, cs, "read_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": hs[2][:8]}))
	assert.True(t, res.IsError)

	// diff by prefixes
	diff := resultText(call(t, cs, "get_diff", args(map[string]any{"path": "a.md", "from_hash": hs[2], "to_hash": hs[0]})))
	assert.Equal(t, "modified a.md\n@@ -1,1 +1,1 @@\n-one\n+three", diff)

	// since: a hash point (exclusive) and the file changes after it
	since := resultText(call(t, cs, "list_files_since", args(map[string]any{"since": hs[2]})))
	assert.Regexp(t, `^modified [0-9a-f]{12} a\.md$`, since)
	h2 := resultText(call(t, cs, "get_history", args(map[string]any{"path": "a.md", "since": hs[2]})))
	assert.Len(t, strings.Split(h2, "\n"), 2, "two commits after the oldest")

	// restore by prefix says which commit, 12 characters
	rest := resultText(call(t, cs, "restore_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": hs[2]})))
	assert.Equal(t, "restored a.md to "+hs[2], strings.SplitN(rest, "\n", 2)[0])
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	again := resultText(call(t, cs, "restore_file_at_version", args(map[string]any{"path": "a.md", "commit_hash": hs[2]})))
	assert.Equal(t, "unchanged a.md: already matches "+hs[2], strings.SplitN(again, "\n", 2)[0])

	// a deleted file lists its deleting commit as 12, and revive takes it
	call(t, cs, "delete_file", args(map[string]any{"path": "a.md"}))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	del := resultText(call(t, cs, "list_deleted", args(nil)))
	f := strings.Fields(del)
	require.Len(t, f, 3, del)
	assert.Regexp(t, `^[0-9a-f]{12}$`, f[2])
	rv := call(t, cs, "revive_file", args(map[string]any{"path": "a.md", "from_commit": f[2]}))
	assert.False(t, rv.IsError, resultText(rv))
	assert.Equal(t, "revived a.md", resultText(rv))
}
