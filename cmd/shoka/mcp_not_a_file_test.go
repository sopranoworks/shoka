package main

// A path that cannot be the file a tool takes is refused in Shoka's words: a directory where a file
// is wanted, and a path that runs through a file.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPTruth_APathThatIsNoFileIsRefusedInTheSameForm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_APathThatIsNoFileIsRefusedInTheSameForm")()
	cs, s, dir := resultsSession(t)
	require.NoError(t, s.WriteFile(surfaceNS, surfaceProj, "d.md/inside.md", "in\n"))
	require.NoError(t, s.WriteFile(surfaceNS, surfaceProj, "f.md", "f\n"))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	commits := commitCount(t, s)

	copyArgs := func(from, to string) map[string]any {
		return map[string]any{"source_namespace": surfaceNS, "source_project_name": surfaceProj,
			"source_path": from, "namespace": surfaceNS, "project_name": surfaceProj, "path": to}
	}
	through := func(verb, path string) string {
		return "failed to " + verb + " file: file not found: ns/proj/" + path + " (the path runs through a file)"
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"copy_file", copyArgs("f.md", "d.md"),
			"failed to copy file: ns/proj/d.md is a directory (copy_file takes a file path as its destination)"},
		{"copy_file", copyArgs("d.md", "new.md"),
			"failed to copy file: ns/proj/d.md is a directory (copy_file takes a file)"},
		{"copy_file", copyArgs("f.md", "f.md/x.md"), through("copy", "f.md/x.md")},
		{"copy_file", copyArgs("f.md/x.md", "new.md"), through("copy", "f.md/x.md")},
		{"move_file", args(map[string]any{"source_path": "d.md", "target_path": "new.md"}),
			"failed to move file: ns/proj/d.md is a directory (move_file takes a file)"},
		{"move_file", args(map[string]any{"source_path": "f.md/x.md", "target_path": "new.md"}), through("move", "f.md/x.md")},
		{"move_file", args(map[string]any{"source_path": "f.md", "target_path": "f.md/x.md"}), through("move", "f.md/x.md")},
		{"write_file", args(map[string]any{"path": "f.md/x.md", "content": "x\n"}), through("write", "f.md/x.md")},
		{"write_file", args(map[string]any{"path": "f.md/y/x.md", "content": "x\n"}), through("write", "f.md/y/x.md")},
		{"append_to_file", args(map[string]any{"path": "f.md/x.md", "content": "x\n"}), through("append to", "f.md/x.md")},
		{"patch_file", args(map[string]any{"path": "f.md/x.md", "old_string": "f", "new_string": "g"}), through("patch", "f.md/x.md")},
	} {
		res := call(t, cs, c.tool, c.args)
		assert.True(t, res.IsError, "%s %v", c.tool, c.args)
		assert.Equal(t, c.want, resultText(res), "%s %v", c.tool, c.args)
	}

	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	assert.Equal(t, commits, commitCount(t, s), "commits")
	got, err := os.ReadFile(filepath.Join(dir, surfaceNS, surfaceProj, "f.md"))
	require.NoError(t, err)
	assert.Equal(t, "f\n", string(got))
	assert.NoFileExists(t, filepath.Join(dir, surfaceNS, surfaceProj, "new.md"))
}
