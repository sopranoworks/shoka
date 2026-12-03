package main

// A write whose path is a directory says so, and what the tool takes.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

func TestMCPTruth_AWriteOfADirectorySaysItIsADirectory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_AWriteOfADirectorySaysItIsADirectory")()
	cs, s, dir := resultsSession(t)
	assert.NoError(t, s.WriteFile(surfaceNS, surfaceProj, "d.md/inside.md", "in\n"))
	assert.NoError(t, s.WriteFile(surfaceNS, surfaceProj, "a.md", "a\n"))
	assert.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	commits := commitCount(t, s)

	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"write_file", map[string]any{"path": "d.md", "content": "x\n"},
			"failed to write file: ns/proj/d.md is a directory (write_file takes a file)"},
		{"append_to_file", map[string]any{"path": "d.md", "content": "x\n"},
			"failed to append to file: ns/proj/d.md is a directory (append_to_file takes a file)"},
		{"patch_file", map[string]any{"path": "d.md", "old_string": "x", "new_string": "y"},
			"failed to patch file: ns/proj/d.md is a directory (patch_file takes a file)"},
		{"move_file", map[string]any{"source_path": "a.md", "target_path": "d.md"},
			"failed to move file: ns/proj/d.md is a directory (move_file takes a file path as its target)"},
	} {
		res := call(t, cs, c.tool, args(c.args))
		assert.True(t, res.IsError, c.tool)
		assert.Equal(t, c.want, resultText(res), c.tool)
	}

	assert.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	assert.Equal(t, commits, commitCount(t, s), "commits")
	entries, err := os.ReadDir(filepath.Join(dir, surfaceNS, surfaceProj, "d.md"))
	assert.NoError(t, err)
	assert.Len(t, entries, 1, "the directory as it was")
	assert.FileExists(t, filepath.Join(dir, surfaceNS, surfaceProj, "a.md"))
}
