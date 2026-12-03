package tools

import (
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

func f64(v float64) *float64 { return &v }
func ip(v int) *int          { return &v }

// One sample per tool, raw: what an agent reads. The contract (docs/contracts/mcp-v1.md, "Result
// forms") shows the same samples; a change here is a change to the contract.
func TestForms_OneSamplePerTool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestForms_OneSamplePerTool")()
	tz := time.FixedZone("JST", 9*3600)
	d1 := time.Date(2026, 12, 2, 0, 31, 6, 0, tz)
	hashA := "4071539be9260f164d5def353bfadfdcd906fbff"
	hashB := "e073baf1ddc9b6a4d76e44f076fe63c0af6a7005"
	op := func(o, p string) string {
		return "Update " + p + "\n\nShoka-User: x <x@y>\nShoka-Agent: inv\nShoka-Op: {\"op\":\"" + o + "\",\"path\":\"" + p + "\"}\n"
	}

	cases := []struct{ name, got, want string }{
		{"list_projects", RenderListProjects(ListProjectsInput{}, ListProjectsOutput{Projects: []string{"docs/notes", "lab/big"}}), "docs/notes\nlab/big"},
		{"list_projects empty", RenderListProjects(ListProjectsInput{}, ListProjectsOutput{}), "no projects"},
		{"get_server_info", RenderServerInfo(GetServerInfoInput{}, GetServerInfoOutput{HTTPListen: ":8080", MCPListen: ":8081", StorageBaseDir: "/data/shoka"}),
			"http :8080\nmcp :8081\nstorage /data/shoka"},
		{"get_server_info busy", RenderServerInfo(GetServerInfoInput{}, GetServerInfoOutput{HTTPListen: ":8080", MCPListen: ":8081", StorageBaseDir: "/d", ExternalURL: "https://s.example", WALPending: 3, WALOldestEntryAgeSecs: 12.4, WALWriteDisabled: true}),
			"http :8080\nmcp :8081\nstorage /d\nexternal_url https://s.example\nwal_pending 3\nwal_oldest_entry_age_s 12\nwal_write_disabled"},
		{"namespace_health", RenderNamespaceHealth(NamespaceHealthInput{}, NamespaceHealthOutput{Report: storage.HealthReport{
			Namespaces: []storage.NamespaceHealth{
				{Name: "docs", Present: true, Healthy: true, Projects: []storage.ProjectHealth{{Name: "notes", State: "healthy"}}},
				{Name: "default", Present: false, Healthy: true},
				{Name: "lab", Present: true, Healthy: false, Projects: []storage.ProjectHealth{{Name: "big", State: "corrupted"}}, Foreign: []storage.ForeignDir{{Name: "stray", Adoptable: true}}},
			},
			ForeignNamespaces: []storage.ForeignDir{{Name: "other", Adoptable: true}}}}),
			"docs\n  notes healthy\nlab unhealthy\n  big corrupted\n  stray foreign adoptable\nother foreign adoptable"},
		{"create_project", RenderCreateProject(CreateProjectInput{Namespace: "docs", ProjectName: "notes"}, CreateProjectOutput{}), "created docs/notes"},
		{"create_project default ns", RenderCreateProject(CreateProjectInput{ProjectName: "notes"}, CreateProjectOutput{}), "created default/notes"},
		{"create_project existed", RenderCreateProject(CreateProjectInput{Namespace: "docs", ProjectName: "notes"}, CreateProjectOutput{Existed: true}), "docs/notes already exists"},
		{"delete_project", RenderDeleteProject(DeleteProjectInput{Namespace: "docs", ProjectName: "notes"}, DeleteProjectOutput{}), "deleted docs/notes"},
		{"create_namespace", RenderCreateNamespace(CreateNamespaceInput{Namespace: "lab"}, CreateNamespaceOutput{}), "created namespace lab"},
		{"create_namespace existed", RenderCreateNamespace(CreateNamespaceInput{Namespace: "lab"}, CreateNamespaceOutput{Existed: true}), "namespace lab already exists"},
		{"delete_namespace", RenderDeleteNamespace(DeleteNamespaceInput{Namespace: "lab"}, DeleteNamespaceOutput{}), "deleted namespace lab"},
		{"move_project", RenderMoveProject(MoveProjectInput{Namespace: "lab", ProjectName: "big", NewNamespace: "docs"}, MoveProjectOutput{}), "moved lab/big -> docs/big"},
		{"rename_project", RenderRenameProject(RenameProjectInput{Namespace: "lab", ProjectName: "big", NewProjectName: "huge"}, RenameProjectOutput{}), "renamed lab/big -> lab/huge"},
		{"rename_namespace", RenderRenameNamespace(RenameNamespaceInput{Namespace: "lab", NewNamespace: "lab2"}, RenameNamespaceOutput{}), "renamed namespace lab -> lab2"},
		{"recover_project", RenderRecoverProject(RecoverProjectInput{}, RecoverProjectOutput{Namespace: "docs", Project: "notes", Recovered: true, State: "healthy"}), "recovered docs/notes"},
		{"recover_project nothing", RenderRecoverProject(RecoverProjectInput{}, RecoverProjectOutput{Namespace: "docs", Project: "notes", State: "healthy", Message: "nothing to recover: docs/notes is healthy"}), "nothing to recover: docs/notes is healthy"},
		{"read_file", RenderReadFile(ReadFileInput{}, ReadFileOutput{ETag: "05e761cc", Content: "---\ntitle: Q1\n---\n# Q1\nShip \"it\" <now>.\n"}), "etag 05e761cc\n\n---\ntitle: Q1\n---\n# Q1\nShip \"it\" <now>.\n"},
		{"read_file_at_version", RenderReadFileAtVersion(ReadFileAtVersionInput{}, ReadFileAtVersionOutput{Content: "# Old\n"}), "# Old\n"},
		{"read_summary", RenderReadSummary(ReadSummaryInput{}, ReadSummaryOutput{ETag: "05e761cc", Size: 74, ModifiedAt: "2026-12-01T15:30:16.123456789Z", Heading: "Q1", Frontmatter: map[string]any{"title": "Q1 plan", "summary": "Quarter one plan", "tags": []any{"a", "b"}}, Excerpt: "Ship the librarian.\nThen rest."}),
			"etag 05e761cc\nsize 74\nmodified 2026-12-01T15:30:16Z\nheading Q1\nsummary: Quarter one plan\ntags: [\"a\",\"b\"]\ntitle: Q1 plan\nexcerpt Ship the librarian.\n  Then rest."},
		{"write_file written", RenderWriteFile(WriteFileInput{Path: "README.md"}, WriteFileOutput{ETag: "a77b"}), "written README.md\netag a77b"},
		{"write_file replaced", RenderWriteFile(WriteFileInput{Path: "README.md"}, WriteFileOutput{ETag: "a77b", Replaced: true}), "replaced README.md\netag a77b"},
		{"write_file unchanged", RenderWriteFile(WriteFileInput{Path: "README.md"}, WriteFileOutput{ETag: "a77b", Replaced: true, Unchanged: true}), "unchanged README.md\netag a77b"},
		{"append_to_file", RenderAppendToFile(AppendToFileInput{Path: "j.md"}, AppendToFileOutput{ETag: "e1"}), "appended j.md\netag e1"},
		{"patch_file", RenderPatchFile(PatchFileInput{Path: "j.md"}, PatchFileOutput{ETag: "e2"}), "patched j.md\netag e2"},
		{"patch_file unchanged", RenderPatchFile(PatchFileInput{Path: "j.md"}, PatchFileOutput{ETag: "e2", Unchanged: true}), "unchanged j.md\netag e2"},
		{"move_file", RenderMoveFile(MoveFileInput{SourcePath: "a.md", TargetPath: "b/a.md"}, MoveFileOutput{NewETag: "e3"}), "moved a.md -> b/a.md\netag e3"},
		{"copy_file", RenderCopyFile(CopyFileInput{SourceNamespace: "docs", SourceProjectName: "notes", SourcePath: "a.md", Namespace: "lab", ProjectName: "big"}, CopyFileOutput{ETag: "e4", Path: "a.md"}), "copied docs/notes/a.md -> lab/big/a.md\netag e4"},
		{"delete_file", RenderDeleteFile(DeleteFileInput{Path: "a.md"}, DeleteFileOutput{}), "deleted a.md"},
		{"list_files", RenderListFiles(ListFilesInput{}, ListFilesOutput{Files: []string{"README.md", "plans/"}, ModifiedAt: map[string]string{"README.md": "2026-12-01T15:30:16.5Z", "plans/": "2026-12-01T15:30:17Z"}}),
			"README.md  2026-12-01T15:30:16Z\nplans/  2026-12-01T15:30:17Z"},
		{"list_files summaries", RenderListFiles(ListFilesInput{IncludeSummaries: true}, ListFilesOutput{Files: []string{"README.md", "plans/"}, ModifiedAt: map[string]string{"README.md": "2026-12-01T15:30:16Z", "plans/": "2026-12-01T15:30:17Z"},
			Summaries: map[string]FileSummary{"README.md": {Heading: "Notes", ETag: "never printed", Frontmatter: map[string]any{"status": "active", "title": "Notes"}}}}),
			"README.md  2026-12-01T15:30:16Z\n  heading Notes\n  status: active\n  title: Notes\nplans/  2026-12-01T15:30:17Z"},
		{"get_history", RenderGetHistory(GetHistoryInput{}, GetHistoryOutput{History: []storage.CommitInfo{
			{Hash: hashA, Date: d1, Author: "inv", Message: op("write", "plans/q2.md")},
			{Hash: hashB, Date: d1, Author: "Test Operator", Message: op("delete", "plans/q1.md")},
			{Hash: hashB, Date: d1, Author: "inv", Message: "Initial commit"},
		}}),
			"4071539be926 2026-12-02T00:31:06+09:00 write inv | Update plans/q2.md\n" +
				"e073baf1ddc9 2026-12-02T00:31:06+09:00 delete \"Test Operator\" | Update plans/q1.md\n" +
				"e073baf1ddc9 2026-12-02T00:31:06+09:00 - inv | Initial commit"},
		{"get_diff", RenderGetDiff(GetDiffInput{}, GetDiffOutput{Diff: storage.FileDiff{Path: "plans/q2.md", Status: "modified", Hunks: []storage.DiffHunk{{OldStart: 1, OldLines: 2, NewStart: 1, NewLines: 3, Lines: []storage.DiffLine{
			{Op: "equal", Text: "# Q2"}, {Op: "delete", Text: "Stabilise."}, {Op: "add", Text: "Stabilise search."}, {Op: "add", Text: "More text."}}}}}}),
			"modified plans/q2.md\n@@ -1,2 +1,3 @@\n # Q2\n-Stabilise.\n+Stabilise search.\n+More text."},
		{"get_diff binary", RenderGetDiff(GetDiffInput{}, GetDiffOutput{Diff: storage.FileDiff{Path: "x.bin", Status: "modified", Binary: true, Suppressed: "binary"}}), "modified x.bin\nbinary"},
		{"get_diff too large", RenderGetDiff(GetDiffInput{}, GetDiffOutput{Diff: storage.FileDiff{Path: "big.md", Status: "modified", Suppressed: "too_large"}}), "modified big.md\nsuppressed too_large"},
		{"list_files_since empty", RenderListFilesSince(ListFilesSinceInput{}, ListFilesSinceOutput{}), "no changes"},
		{"get_history empty", RenderGetHistory(GetHistoryInput{}, GetHistoryOutput{}), "no commits"},
		{"list_deleted empty", RenderListDeleted(ListDeletedInput{}, ListDeletedOutput{}), "no deleted files"},
		{"list_files empty", RenderListFiles(ListFilesInput{}, ListFilesOutput{}), "no files"},
		{"list_files_since", RenderListFilesSince(ListFilesSinceInput{}, ListFilesSinceOutput{Changes: []storage.FileChange{{Kind: "modified", Hash: hashA, Path: "plans/q2.md"}, {Kind: "added", Hash: hashB, Path: "my notes.md"}}}),
			"modified 4071539be926 plans/q2.md\nadded e073baf1ddc9 my notes.md"},
		{"list_deleted", RenderListDeleted(ListDeletedInput{}, ListDeletedOutput{Deleted: []DeletedFileOut{{Path: "plans/q1-moved.md", DeletedAt: "2026-12-01T15:30:16.987Z", DeletionCommit: "25b1d8e1646c49bb58ce2b7925a874b0196d67ba"}}}),
			"plans/q1-moved.md 2026-12-01T15:30:16Z 25b1d8e1646c"},
		{"revive_file", RenderReviveFile(ReviveFileInput{}, ReviveFileOutput{Revived: true, Path: "plans/q1.md"}), "revived plans/q1.md"},
		{"restore_file_at_version restored", RenderRestoreFile(RestoreFileAtVersionInput{}, RestoreFileAtVersionOutput{Restored: true, Path: "a.md", Commit: hashA, ETag: "e5"}), "restored a.md to 4071539be926\netag e5"},
		{"restore_file_at_version unchanged", RenderRestoreFile(RestoreFileAtVersionInput{}, RestoreFileAtVersionOutput{NoChange: true, Path: "a.md", Commit: hashA, ETag: "e5"}), "unchanged a.md: already matches 4071539be926\netag e5"},
		{"search_files exact", RenderSearchFiles(SearchFilesInput{}, SearchFilesOutput{Matches: []storage.SearchMatch{{Path: "beacon-log.md"}, {Path: "notes.md", Snippet: "the beacon burns here\ntrailing", Offset: 2}}}),
			"beacon-log.md\nnotes.md:2\n  the beacon burns here\n  trailing"},
		{"search_files hybrid", RenderSearchFiles(SearchFilesInput{}, SearchFilesOutput{Spread: f64(0.21), Unindexed: 3, Matches: []storage.SearchMatch{
			{Path: "docs/note-00.md", Snippet: "...under load.\n\nParagraph 0.", Offset: 7, Match: "exact", Similarity: f64(0.8123), Lexical: f64(9.94), ChunkOffset: ip(7), WindowOffset: ip(0)},
			{Path: "docs/note-05.md", Match: "semantic", Similarity: f64(0.55), ChunkOffset: ip(12), WindowOffset: ip(40), Resembles: &search.Resemblance{Path: "docs/note-00.md", Similarity: 0.931}}}}),
			"docs/note-00.md:7 exact sim 0.81 bm25 9.9\n  ...under load.\n  \n  Paragraph 0.\ndocs/note-05.md semantic sim 0.55 chunk 12 window 40 resembles 0.93 docs/note-00.md\nspread 0.21\nunindexed 3"},
		{"search_files none", RenderSearchFiles(SearchFilesInput{}, SearchFilesOutput{}), "no matches"},
		{"search_files degraded", RenderSearchFiles(SearchFilesInput{}, SearchFilesOutput{Degraded: true, Notice: "no embedding backend", Truncated: true}), "no matches\ndegraded\nnotice no embedding backend\ntruncated"},
		{"ask_the_librarian", RenderAsk(AskTheLibrarianInput{}, AskTheLibrarianOutput{Unindexed: 2, Passages: []librarian.Passage{
			{Reference: librarian.Reference{Marker: "[[ref:1]]", Path: "docs/a.md", Status: "read"}, Text: "First.\nSecond."},
			{Reference: librarian.Reference{Marker: "[[ref:6]]", Path: "docs/b.md", Status: "listed"}, Text: "a snippet"}}}),
			"[[ref:1]] docs/a.md (read)\n  First.\n  Second.\n[[ref:6]] docs/b.md (listed)\n  a snippet\nunindexed 2"},
		{"ask_the_librarian none", RenderAsk(AskTheLibrarianInput{}, AskTheLibrarianOutput{SearchedAndNotFound: true}), "searched and found nothing"},
		{"subscribe", RenderSubscribe(SubscribeInput{}, SubscribeOutput{Pattern: "docs/notes/plans/", Patterns: []string{"docs/notes/plans/", "lab/big/x"}}), "subscribed docs/notes/plans/\nsubscriptions:\n  docs/notes/plans/\n  lab/big/x"},
		{"unsubscribe", RenderUnsubscribe(UnsubscribeInput{Pattern: "docs/notes/plans/"}, UnsubscribeOutput{Unsubscribed: true, Patterns: []string{"lab/big/x"}}), "unsubscribed docs/notes/plans/\nsubscriptions:\n  lab/big/x"},
		{"unsubscribe all", RenderUnsubscribe(UnsubscribeInput{}, UnsubscribeOutput{Cleared: true, Unsubscribed: true, Removed: []string{"a/b/", "c/d/x"}}), "unsubscribed a/b/\nunsubscribed c/d/x\nno subscriptions"},
		{"unsubscribe all, none", RenderUnsubscribe(UnsubscribeInput{}, UnsubscribeOutput{Cleared: true}), "no subscriptions"},
		{"unsubscribe unknown", RenderUnsubscribe(UnsubscribeInput{Pattern: "a/b/"}, UnsubscribeOutput{}), "not subscribed a/b/\nno subscriptions"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, c.got, c.name)
	}
}

// An error is one line with no server path and no doubled prefix, and says what to do where it can.
func TestErrorScrubber(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestErrorScrubber")()
	scrub := ErrorScrubber("/srv/shoka/data")
	for in, want := range map[string]string{
		"failed to read file: failed to read file: open /srv/shoka/data/docs/notes/plans/nope.md: no such file or directory": "failed to read file: file not found: docs/notes/plans/nope.md (list_files shows what exists)",
		"failed to list files: open /srv/shoka/data/docs/notes/zz: not a directory":                                          "failed to list files: open docs/notes/zz: not a directory",
		"etag conflict: file is now at abc (you sent if_match def); re-read the file and retry with the current etag":        "etag conflict: file is now at abc (you sent if_match def); re-read the file and retry with the current etag",
		"line one\nline two": "line one line two",
	} {
		assert.Equal(t, want, scrub(in))
		assert.False(t, strings.Contains(scrub(in), "/srv/shoka"), in)
	}
	assert.Equal(t, "a: b", ErrorScrubber("")("a: a: b"))
}
