package storage

// What every MCP tool asks of the store, asked while every pass is held, of a project the pass
// is not working on (the calls that go over every namespace go over the pass's too). That each
// method a tool's handler reaches is asked here or in another held case is checked from the tree
// itself (internal/archlint, TestEveryToolIsHeld).

import (
	"context"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// toolCalls prepares projects of their own and answers the calls on them. Each is made once and
// no two of them are on the same thing.
func toolCalls(f *passFixture) []passCall {
	ctx := context.Background()
	t, s := f.t, f.s
	drained := func() { require.True(t, s.WaitForWAL(walDrainCeilingSweep)) }
	for _, p := range []string{"p", "gone", "missing", "orph"} {
		require.NoError(t, s.CreateProject("tools", p))
	}
	version := func(path, content string) string {
		f.write("tools/p", path, content)
		drained()
		h, err := s.GetHistory(ctx, "tools", "p", path, 1)
		require.NoError(t, err)
		return h[0].Hash
	}
	first, second := version("v.md", "one\n"), version("v.md", "a needle\n")
	before := version("restore.md", "one\n")
	version("restore.md", "two\n")
	version("a.md", "start\n")
	removed := gone(f, "tools/p", "gone.md")
	_, err := s.CreateNamespace("hollow")
	require.NoError(t, err)
	_, err = s.CreateNamespace("lost")
	require.NoError(t, err)
	require.NoError(t, s.CreateProject("adoptme", "x"))
	drained()
	require.NoError(t, s.nsReg.RemoveNamespace("adoptme"))
	for _, dir := range []string{"tools/missing", "tools/orph", "lost"} {
		require.NoError(t, os.RemoveAll(f.project(dir)))
	}

	return []passCall{
		{name: "append", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.AppendToFile(ctx, "", "tools", "p", "a.md", "more\n", "end", "", nil)
			return err
		}},
		{name: "write, reporting", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.WriteReporting(ctx, "", "tools", "p", "w.md", "new\n", nil)
			return err
		}},
		{name: "restore a version", run: func(s *FSGitStorage, _, _ string) error {
			_, _, err := s.RestoreFileToVersion(ctx, "", "tools", "p", "restore.md", before, nil)
			return err
		}},
		{name: "revive", run: func(s *FSGitStorage, _, _ string) error {
			return s.ReviveFile(ctx, "tools", "p", "gone.md", removed, nil)
		}},
		{name: "create a project", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.CreateProjectCtx(ctx, "tools", "created")
			return err
		}},
		{name: "delete a project", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.DeleteProjectOutcome(ctx, "tools", "gone")
			return err
		}},
		{name: "delete an empty namespace", run: func(s *FSGitStorage, _, _ string) error { return s.DeleteNamespace(ctx, "hollow") }},
		{name: "diff two versions", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.DiffVersions(ctx, "tools", "p", "v.md", first, second)
			return err
		}},
		{name: "history of a file", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.GetHistory(ctx, "tools", "p", "v.md", 0)
			return err
		}},
		{name: "resolve a commit", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.ResolveCommit("tools", "p", first[:MinCommitRefLen])
			return err
		}},
		{name: "changes since a commit", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.ListFilesSince(ctx, "tools", "p", first)
			return err
		}},
		{name: "read a version", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.ReadFileAtVersion("tools", "p", "v.md", first)
			return err
		}},
		{name: "list files", run: func(s *FSGitStorage, _, _ string) error { _, _, err := s.ListFiles("tools", "p", ""); return err }},
		{name: "list projects", run: func(s *FSGitStorage, _, _ string) error { _, err := s.ListProjects("tools"); return err }},
		{name: "list every project", run: func(s *FSGitStorage, _, _ string) error { _, err := s.ListAllProjects(); return err }},
		{name: "modification time", run: func(s *FSGitStorage, _, _ string) error { _, err := s.StatModTime("tools", "p", "v.md"); return err }},
		{name: "search", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.SearchFiles("tools", "p", "needle", "both", "", "")
			return err
		}},
		{name: "hybrid search", run: func(s *FSGitStorage, _, _ string) error {
			s.VectorConfigured()
			_, err := s.SearchFilesHybrid(ctx, "tools", "p", "needle", "both", 5, "", "")
			return err
		}},
		{name: "health of every namespace", run: func(s *FSGitStorage, _, _ string) error { s.CheckAllHealth(); return nil }},
		{name: "recover a project", run: func(s *FSGitStorage, _, _ string) error {
			s.ProjectExists("tools", "p")
			s.State("tools", "p")
			_, err := s.ResyncToHead("tools", "p")
			return err
		}},
		{name: "server information", run: func(s *FSGitStorage, _, _ string) error {
			s.WALPending()
			s.WALOldestEntryAge()
			s.WALWriteDisabled()
			return nil
		}},
		{name: "what the librarian asks", run: func(s *FSGitStorage, _, _ string) error {
			s.Logger()
			_, err := s.ProjectPath("tools", "p")
			return err
		}},
		{name: "adopt a project", run: func(s *FSGitStorage, _, _ string) error { _, err := s.AdoptForeign("adoptme", "x"); return err }},
		{name: "clean an orphaned sibling", run: func(s *FSGitStorage, _, _ string) error {
			_, err := s.CleanOrphanedSibling("tools", "orph")
			return err
		}},
		{name: "drop a missing project", run: func(s *FSGitStorage, _, _ string) error {
			_, _, err := s.DropMissingProject("tools", "missing")
			return err
		}},
		{name: "drop a missing namespace", run: func(s *FSGitStorage, _, _ string) error {
			_, _, err := s.DropMissingNamespace("lost")
			return err
		}},
	}
}

func TestBackgroundPasses_EveryToolCallIsAnsweredWhileEveryPassIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_EveryToolCallIsAnsweredWhileEveryPassIsHeld")()
	for _, c := range passCases() {
		t.Run(c.name, func(t *testing.T) { holdPass(t, c, toolCalls) })
	}
}
