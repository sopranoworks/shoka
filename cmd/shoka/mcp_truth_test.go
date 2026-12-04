package main

// A result says what happened: a delete of a path that is not there is a refusal, an unsubscribe says what it
// removed, and recover_project says which of recovered / nothing to recover / could not.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPTruth_DeleteOfAPathThatIsNotThereIsARefusal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_DeleteOfAPathThatIsNotThereIsARefusal")()
	cs, s, _ := resultsSession(t)
	before := commitCount(t, s)

	res := call(t, cs, "delete_file", args(map[string]any{"path": "nope.md"}))
	text := resultText(res)
	assert.True(t, res.IsError, "delete of a missing path answered %q", text)
	assert.Equal(t, "failed to delete file: file not found: ns/proj/nope.md (list_files shows what exists)", text)

	assert.Equal(t, before, commitCount(t, s), "a refused delete commits nothing")
	deleted := call(t, cs, "list_deleted", args(nil))
	assert.NotContains(t, resultText(deleted), "nope.md", "a refused delete reaches the deleted log")

	// The same call on a file that is there still deletes it.
	_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, "a.md", "one\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	ok := call(t, cs, "delete_file", args(map[string]any{"path": "a.md"}))
	assert.False(t, ok.IsError)
	assert.Equal(t, "deleted a.md", resultText(ok))
	// ... and a second delete of it is the refusal.
	again := call(t, cs, "delete_file", args(map[string]any{"path": "a.md"}))
	assert.True(t, again.IsError, "deleting twice answered %q", resultText(again))
}

func commitCount(t *testing.T, s *storage.FSGitStorage) int {
	t.Helper()
	h, err := s.GetHistory(context.Background(), surfaceNS, surfaceProj, "", 1000)
	require.NoError(t, err)
	return len(h)
}

func TestMCPTruth_UnsubscribeSaysWhatItRemoved(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_UnsubscribeSaysWhatItRemoved")()
	cs, _, _ := resultsSession(t)

	none := call(t, cs, "unsubscribe", map[string]any{})
	assert.False(t, none.IsError)
	assert.Equal(t, "no subscriptions", resultText(none), "nothing was subscribed, and the answer must not say it cleared something")

	call(t, cs, "subscribe", map[string]any{"pattern": "ns/proj/plans/"})
	call(t, cs, "subscribe", map[string]any{"pattern": "ns/proj/notes/"})
	all := call(t, cs, "unsubscribe", map[string]any{})
	assert.Equal(t, "unsubscribed ns/proj/notes/\nunsubscribed ns/proj/plans/\nno subscriptions", resultText(all))

	again := call(t, cs, "unsubscribe", map[string]any{})
	assert.Equal(t, "no subscriptions", resultText(again))

	// One pattern: removed, or not subscribed.
	call(t, cs, "subscribe", map[string]any{"pattern": "ns/proj/plans/"})
	one := call(t, cs, "unsubscribe", map[string]any{"pattern": "ns/proj/plans/"})
	assert.Equal(t, "unsubscribed ns/proj/plans/\nno subscriptions", resultText(one))
	missing := call(t, cs, "unsubscribe", map[string]any{"pattern": "ns/proj/plans/"})
	assert.Equal(t, "not subscribed ns/proj/plans/\nno subscriptions", resultText(missing))
}

func TestMCPTruth_RecoverProjectSaysWhichOfThree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_RecoverProjectSaysWhichOfThree")()
	cs, s, dir := resultsSession(t)
	_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, "a.md", "one\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	// Nothing to recover: a healthy project is not a recovery, and the answer says so, as a plain result.
	nothing := call(t, cs, "recover_project", args(nil))
	assert.False(t, nothing.IsError)
	assert.Equal(t, "nothing to recover: ns/proj is healthy", resultText(nothing))

	// Could not: genuine uncommitted drift stays corrupted. An isError with the reason, one line.
	require.NoError(t, os.WriteFile(filepath.Join(dir, surfaceNS, surfaceProj, "a.md"), []byte("edited behind shoka's back\n"), 0o644))
	could := call(t, cs, "recover_project", args(nil))
	assert.True(t, could.IsError, "recover_project that recovered nothing answered %q", resultText(could))
	assert.True(t, strings.HasPrefix(resultText(could), "could not recover ns/proj: "), resultText(could))
	assert.NotContains(t, resultText(could), "\n")
	assert.Contains(t, resultText(could), "accept-working-tree")

	// Recovered: the drift is resolved by hand, the project was corrupted, and now it is not.
	require.NoError(t, os.WriteFile(filepath.Join(dir, surfaceNS, surfaceProj, "a.md"), []byte("one\n"), 0o644))
	rec := call(t, cs, "recover_project", args(nil))
	assert.False(t, rec.IsError, resultText(rec))
	assert.Equal(t, "recovered ns/proj", resultText(rec))
}

// The sweep of the other tools: for a no-op or a missing target, what each says. A tool that has no row
// here has neither (a read that cannot miss, or an operation that always does what it says), or its
// no-op is true as stated; the argument for each is in the report.
func TestMCPTruth_NoOpsAndMissingTargetsSayWhatHappened(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPTruth_NoOpsAndMissingTargetsSayWhatHappened")()
	cs, s, _ := resultsSession(t)
	_, err := s.Write(context.Background(), "", surfaceNS, surfaceProj, "a.md", "one\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	before := commitCount(t, s)
	hist, err := s.GetHistory(context.Background(), surfaceNS, surfaceProj, "a.md", 1)
	require.NoError(t, err)
	head := hist[0].Hash[:12]

	rows := []struct {
		tool    string
		in      map[string]any
		isError bool
		prefix  string
	}{
		{"write_file", args(map[string]any{"path": "a.md", "content": "one\n"}), false, "unchanged a.md\netag "},
		{"patch_file", args(map[string]any{"path": "a.md", "old_string": "one", "new_string": "one"}), false, "unchanged a.md\netag "},
		{"list_files", args(map[string]any{"path": "nodir"}), true, "failed to list files: file not found: ns/proj/nodir (list_files shows what exists)"},
		{"get_history", args(map[string]any{"path": "zz.md"}), false, "no commits"},
		{"list_files_since", args(map[string]any{"since": "2999-01-01T00:00:00Z"}), false, "no changes"},
		{"list_deleted", args(nil), false, "no deleted files"},
		{"get_diff", args(map[string]any{"path": "a.md", "from_hash": head, "to_hash": head}), false, ""},
		{"create_project", args(nil), false, "ns/proj already exists"},
		{"delete_project", map[string]any{"namespace": surfaceNS, "project_name": "nope"}, true, "failed to delete project: project not found: ns/nope"},
		{"create_namespace", map[string]any{"namespace": "nsx"}, false, "created namespace nsx"},
		{"create_namespace", map[string]any{"namespace": "nsx"}, false, "namespace nsx already exists"},
		{"delete_namespace", map[string]any{"namespace": "nsx"}, false, "deleted namespace nsx"},
		{"delete_namespace", map[string]any{"namespace": "nsx"}, true, "failed to delete namespace: namespace not found: nsx"},
		{"namespace_recover", map[string]any{"namespace": surfaceNS, "action": "drop_missing", "project_name": "nope"}, false, "nothing to drop: ns/nope is not in the managed set"},
		{"namespace_recover", map[string]any{"namespace": surfaceNS, "action": "clean_orphaned", "project_name": "nope"}, false, "nothing to clean: ns/nope has no orphaned databases"},
		{"namespace_recover", map[string]any{"namespace": surfaceNS, "action": "adopt", "project_name": surfaceProj}, false, "nothing to adopt: ns/proj is already managed"},
		{"recover_project", map[string]any{"namespace": surfaceNS, "project_name": "nope"}, true, "recover_project failed: project not found: ns/nope"},
		{"list_projects", map[string]any{"namespace": "nonesuch"}, false, "no projects"},
	}
	for _, r := range rows {
		res := call(t, cs, r.tool, r.in)
		text := resultText(res)
		assert.Equal(t, r.isError, res.IsError, "%s %v answered %q", r.tool, r.in, text)
		assert.True(t, strings.HasPrefix(text, r.prefix), "%s answered %q, want it to begin %q", r.tool, text, r.prefix)
		assert.NotEmpty(t, text, "%s answered an empty text", r.tool)
	}
	assert.Equal(t, before, commitCount(t, s), "none of these no-ops commits")
}
