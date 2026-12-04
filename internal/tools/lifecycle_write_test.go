package tools

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write found its project writable and has not yet taken its file's lock when the project is
// deleted, moved or renamed, itself or with its namespace. It is refused: nothing appears where
// the project was, nothing is recorded for it, and where the project went it is as it was.

type writer struct {
	name string
	call func(s *storage.FSGitStorage, first string) string
}

func writers() []writer {
	write := func(path string) func(*storage.FSGitStorage, string) string {
		return func(s *storage.FSGitStorage, _ string) string {
			in := WriteFileInput{Namespace: "ns", ProjectName: "p", Path: path, Content: "late\n"}
			res, out, _ := WriteFileHandler(s)(superUser, nil, in)
			return said(res, RenderWriteFile(in, out))
		}
	}
	return []writer{
		{"write_file, a new path", write("new.md")},
		{"write_file, over a file", write("a.md")},
		{"patch_file", func(s *storage.FSGitStorage, _ string) string {
			in := PatchFileInput{Namespace: "ns", ProjectName: "p", Path: "a.md", OldString: "two", NewString: "late"}
			res, out, _ := PatchFileHandler(s)(superUser, nil, in)
			return said(res, RenderPatchFile(in, out))
		}},
		{"append_to_file", func(s *storage.FSGitStorage, _ string) string {
			in := AppendToFileInput{Namespace: "ns", ProjectName: "p", Path: "a.md", Content: "late\n"}
			res, out, _ := AppendToFileHandler(s)(superUser, nil, in)
			return said(res, RenderAppendToFile(in, out))
		}},
		{"restore_file_at_version", func(s *storage.FSGitStorage, first string) string {
			in := RestoreFileAtVersionInput{Namespace: "ns", ProjectName: "p", Path: "a.md", CommitHash: first}
			res, out, _ := RestoreFileAtVersionHandler(s)(superUser, nil, in)
			return said(res, RenderRestoreFile(in, out))
		}},
		{"revive_file", func(s *storage.FSGitStorage, _ string) string {
			in := ReviveFileInput{Namespace: "ns", ProjectName: "p", Path: "gone.md"}
			res, out, _ := ReviveFileHandler(s)(superUser, nil, in)
			return said(res, RenderReviveFile(in, out))
		}},
		{"copy_file", func(s *storage.FSGitStorage, _ string) string {
			in := CopyFileInput{SourceNamespace: "src", SourceProjectName: "from", SourcePath: "c.md", Namespace: "ns", ProjectName: "p"}
			res, out, _ := CopyFileHandler(s)(superUser, nil, in)
			return said(res, RenderCopyFile(in, out))
		}},
		{"move_file", func(s *storage.FSGitStorage, _ string) string {
			in := MoveFileInput{Namespace: "ns", ProjectName: "p", SourcePath: "a.md", TargetPath: "b.md"}
			res, out, _ := MoveFileHandler(s)(superUser, nil, in)
			return said(res, RenderMoveFile(in, out))
		}},
		{"delete_file", func(s *storage.FSGitStorage, _ string) string {
			in := DeleteFileInput{Namespace: "ns", ProjectName: "p", Path: "a.md"}
			res, out, _ := DeleteFileHandler(s)(superUser, nil, in)
			return said(res, RenderDeleteFile(in, out))
		}},
	}
}

type lifecycleChange struct {
	name string
	call func(*storage.FSGitStorage) string
	done string    // what it says
	now  [2]string // the namespace and name the project has afterwards; empty when it is gone
}

func lifecycleChanges() []lifecycleChange {
	return []lifecycleChange{
		{"delete_project", deleteProject, "deleted ns/p", [2]string{}},
		{"move_project", moveProject, "moved ns/p -> other/p", [2]string{"other", "p"}},
		{"rename_project", renameProject, "renamed ns/p -> ns/q", [2]string{"ns", "q"}},
		{"rename_namespace", renameNamespace("ns", "nt"), "renamed namespace ns -> nt", [2]string{"nt", "p"}},
	}
}

// filesUnder is every file below dir, .git left out, with its content.
func filesUnder(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		content, _ := os.ReadFile(p)
		out = append(out, filepath.ToSlash(rel)+"="+strings.TrimSpace(string(content)))
		return nil
	})
	sort.Strings(out)
	return out
}

func lostAndFound(dir string) []string {
	var out []string
	found, _ := filepath.Glob(filepath.Join(dir, "*", ".shoka-lostfound"))
	for _, d := range found {
		out = append(out, filesUnder(d)...)
	}
	return out
}

func TestAWriteBesideItsProjectBeingDeletedOrMovedIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAWriteBesideItsProjectBeingDeletedOrMovedIsRefused")()
	for _, change := range lifecycleChanges() {
		for _, w := range writers() {
			t.Run(change.name+"/"+w.name, func(t *testing.T) {
				dir := t.TempDir()
				s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{})
				require.NoError(t, err)
				t.Cleanup(func() { _ = s.Close() })
				require.NoError(t, s.CreateProject("ns", "p"))
				require.NoError(t, s.CreateProject("src", "from"))
				_, err = s.CreateNamespace("other")
				require.NoError(t, err)
				require.NoError(t, s.WriteFile("src", "from", "c.md", "copied\n"))
				require.NoError(t, s.WriteFile("ns", "p", "a.md", "one\n"))
				require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
				history, err := s.GetHistory(context.Background(), "ns", "p", "a.md", 1)
				require.NoError(t, err)
				require.NoError(t, s.WriteFile("ns", "p", "a.md", "two\n"))
				require.NoError(t, s.WriteFile("ns", "p", "gone.md", "gone\n"))
				require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
				require.NoError(t, s.DeleteFile("ns", "p", "gone.md"))
				require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

				held, release := make(chan struct{}), make(chan struct{})
				only := make(chan struct{}, 1)
				only <- struct{}{}
				s.SetDecidedHook(func(op, name string) {
					if op != "checked" || !strings.HasPrefix(name, "ns/p/") {
						return
					}
					select {
					case <-only:
						close(held)
						<-release
					default:
					}
				})
				answer := make(chan string, 1)
				go func() { answer <- w.call(s, history[0].Hash) }()
				select {
				case <-held:
				case said := <-answer:
					t.Fatalf("the write answered without being held: %s", said)
				}
				require.Equal(t, change.done, change.call(s), "the change, run while the write is held")
				close(release)
				said := <-answer
				require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

				old := filesUnder(filepath.Join(dir, "ns", "p"))
				lost := lostAndFound(dir)
				t.Logf("the write said %q; at ns/p: %q; in lost+found: %q", said, old, lost)
				assert.True(t, strings.HasPrefix(said, "refused: ") && strings.Contains(said, "not found"), "the write said %q", said)
				assert.NoDirExists(t, filepath.Join(dir, "ns", "p"))
				assert.Empty(t, lost, "lost+found")
				if ns, name := change.now[0], change.now[1]; ns != "" {
					assert.Equal(t, []string{"a.md=two"}, filesUnder(filepath.Join(dir, ns, name)), "the project where it went")
					drift, err := s.DetectDrift(ns, name)
					require.NoError(t, err)
					assert.Equal(t, storage.StateHealthy, drift.State, "%+v", drift)
				}
			})
		}
	}
}
