package main

// delete_file takes a file. A directory, or a path that runs through a file, is refused before anything
// is written: neither the repository's tree nor the deleted log may lose what is still on disk.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPTruth_DeleteFileOfWhatIsNotAFileWritesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_DeleteFileOfWhatIsNotAFileWritesNothing")()
	cs, s, dir := resultsSession(t)
	proj := filepath.Join(dir, surfaceNS, surfaceProj)
	write := func(p, content string) {
		_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, p, content, nil)
		require.NoError(t, err)
		require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	}
	write("f.md", "f\n")
	write("d/a.md", "one\n")
	write("x/y/z.md", "z\n")
	// Deleting the only file under x/y reaps x/y and leaves x, an empty directory.
	require.NoError(t, s.Delete(context.Background(), "", surfaceNS, surfaceProj, "x/y/z.md", nil))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	tree := func() string {
		out, err := exec.Command("git", "-C", proj, "ls-tree", "-r", "--name-only", "HEAD").CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	before, beforeTree := commitCount(t, s), tree()
	require.Equal(t, "d/a.md\nf.md\n", beforeTree)

	for _, c := range []struct{ path, want string }{
		{"d", "failed to delete file: ns/proj/d is a directory (delete_file takes a file)"},
		{"x", "failed to delete file: ns/proj/x is a directory (delete_file takes a file)"},
		{".", "failed to delete file: ns/proj/. is a directory (delete_file takes a file)"},
		{"f.md/under.md", "failed to delete file: file not found: ns/proj/f.md/under.md (list_files shows what exists)"},
		{"d/a.md/y/under.md", "failed to delete file: file not found: ns/proj/d/a.md/y/under.md (list_files shows what exists)"},
	} {
		res := call(t, cs, "delete_file", args(map[string]any{"path": c.path}))
		require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
		assert.True(t, res.IsError, "delete_file %q answered %q", c.path, resultText(res))
		assert.Equal(t, c.want, resultText(res))
		assert.Equal(t, before, commitCount(t, s), "delete_file %q committed", c.path)
		assert.Equal(t, beforeTree, tree(), "delete_file %q changed what the repository holds", c.path)
	}
	assert.Equal(t, "x/y/z.md", firstField(resultText(call(t, cs, "list_deleted", args(nil)))), "only the real delete is on record")
	assert.DirExists(t, filepath.Join(proj, "x"))
	got, err := os.ReadFile(filepath.Join(proj, "d", "a.md"))
	require.NoError(t, err)
	assert.Equal(t, "one\n", string(got))
}

// firstField is the first word of a listing, which for a one-line listing is its one path.
func firstField(listing string) string {
	if f := strings.Fields(listing); len(f) == 3 {
		return f[0]
	}
	return listing
}
