package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a tool says it did is decided where it is done. In each case one call is held between its
// decision and its action while a second reaches the same decision: the second waits for the lock
// the first holds, and answers from what it then finds. Without that lock the second runs to its end
// while the first is held, and the first's answer (or the file) no longer matches what happened.
type decision struct {
	name string
	op   string // the operation whose first decision is held
	// arrange puts the storage in the state the case starts from and returns the two calls.
	arrange func(t *testing.T, s *storage.FSGitStorage, dir string) (held, second func() string)
	want    [2]string // the held call's answer, the second's
	after   func(t *testing.T, dir string)
}

var superUser = auth.WithPrincipal(context.Background(), auth.Principal{Scope: "*"})

// said is a result as its first line, with a refusal marked.
func said(res *mcp.CallToolResult, text string) string {
	if res != nil && res.IsError {
		return "refused: " + res.Content[0].(*mcp.TextContent).Text
	}
	first, _, _ := strings.Cut(text, "\n")
	return first
}

func twice(call func(s *storage.FSGitStorage) string, prepare func(t *testing.T, s *storage.FSGitStorage, dir string)) func(*testing.T, *storage.FSGitStorage, string) (func() string, func() string) {
	return func(t *testing.T, s *storage.FSGitStorage, dir string) (func() string, func() string) {
		if prepare != nil {
			prepare(t, s, dir)
		}
		one := func() string { return call(s) }
		return one, one
	}
}

func recoverNS(action, project string) func(s *storage.FSGitStorage) string {
	return func(s *storage.FSGitStorage) string {
		res, out, _ := NamespaceRecoverHandler(s)(superUser, nil, NamespaceRecoverInput{Action: action, Namespace: "ns", ProjectName: project})
		return said(res, out.Message)
	}
}

func writeA(s *storage.FSGitStorage, content string) string {
	in := WriteFileInput{Namespace: "ns", ProjectName: "p", Path: "a.md", Content: content}
	res, out, _ := WriteFileHandler(s)(superUser, nil, in)
	return said(res, RenderWriteFile(in, out))
}

func seedA(t *testing.T, s *storage.FSGitStorage, _ string) {
	require.NoError(t, s.WriteFile("ns", "p", "a.md", "one\n"))
}

func fileIs(want string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		got, err := os.ReadFile(filepath.Join(dir, "ns", "p", "a.md"))
		require.NoError(t, err)
		assert.Equal(t, want, string(got), "the file after both calls")
	}
}

// foreign copies a repository into ns/<name> without Shoka knowing of it.
func foreign(name string) func(*testing.T, *storage.FSGitStorage, string) {
	return func(t *testing.T, _ *storage.FSGitStorage, dir string) {
		require.NoError(t, os.CopyFS(filepath.Join(dir, "ns", name), os.DirFS(filepath.Join(dir, "ns", "p"))))
	}
}

const noSuchProject = "refused: failed to delete project: project not found: ns/p"

// purges records the grants the storage took away.
type purges struct{ names []string }

func (p *purges) PurgeProject(ns, proj string) error {
	p.names = append(p.names, ns+"/"+proj)
	return nil
}
func (p *purges) PurgeNamespace(ns string) error         { p.names = append(p.names, ns); return nil }
func (p *purges) RewriteProject(_, _, _, _ string) error { return nil }
func (p *purges) RewriteNamespace(_, _ string) error     { return nil }

func deleteProject(s *storage.FSGitStorage) string {
	in := DeleteProjectInput{Namespace: "ns", ProjectName: "p"}
	res, out, _ := DeleteProjectHandler(s)(superUser, nil, in)
	return said(res, RenderDeleteProject(in, out))
}

func renameProject(s *storage.FSGitStorage) string {
	in := RenameProjectInput{Namespace: "ns", ProjectName: "p", NewProjectName: "q"}
	res, out, _ := RenameProjectHandler(s)(superUser, nil, in)
	return said(res, RenderRenameProject(in, out))
}

func moveProject(s *storage.FSGitStorage) string {
	in := MoveProjectInput{Namespace: "ns", ProjectName: "p", NewNamespace: "other"}
	res, out, _ := MoveProjectHandler(s)(superUser, nil, in)
	return said(res, RenderMoveProject(in, out))
}

func renameNamespace(from, to string) func(*storage.FSGitStorage) string {
	return func(s *storage.FSGitStorage) string {
		in := RenameNamespaceInput{Namespace: from, NewNamespace: to}
		res, out, _ := RenameNamespaceHandler(s)(superUser, nil, in)
		return said(res, RenderRenameNamespace(in, out))
	}
}

func deleteNamespace(name string) func(*storage.FSGitStorage) string {
	return func(s *storage.FSGitStorage) string {
		in := DeleteNamespaceInput{Namespace: name}
		res, out, _ := DeleteNamespaceHandler(s)(superUser, nil, in)
		return said(res, RenderDeleteNamespace(in, out))
	}
}

// beside is a case of two lifecycle calls on ns/p, with a second, empty namespace "other" there.
// purged is every grant taken away; survives is the project that must still be on disk.
func beside(name, op string, held, second func(*storage.FSGitStorage) string, want [2]string, purged, survives []string) decision {
	record := &purges{}
	return decision{name: name, op: op, want: want,
		arrange: func(t *testing.T, s *storage.FSGitStorage, _ string) (func() string, func() string) {
			_, err := s.CreateNamespace("other")
			require.NoError(t, err)
			s.SetScopeCleaner(record)
			return func() string { return held(s) }, func() string { return second(s) }
		},
		after: func(t *testing.T, dir string) {
			assert.Equal(t, purged, record.names, "grants taken away")
			for _, p := range survives {
				assert.DirExists(t, filepath.Join(dir, p, ".git"))
			}
		}}
}

func decisions() []decision {
	return []decision{
		{name: "create_project", op: "create_project",
			arrange: twice(func(s *storage.FSGitStorage) string {
				in := CreateProjectInput{Namespace: "ns", ProjectName: "new"}
				res, out, _ := CreateProjectHandler(s)(superUser, nil, in)
				return said(res, RenderCreateProject(in, out))
			}, nil),
			want: [2]string{"created ns/new", "ns/new already exists"}},
		{name: "create_namespace", op: "create_namespace",
			arrange: twice(func(s *storage.FSGitStorage) string {
				in := CreateNamespaceInput{Namespace: "fresh"}
				res, out, _ := CreateNamespaceHandler(s)(superUser, nil, in)
				return said(res, RenderCreateNamespace(in, out))
			}, nil),
			want: [2]string{"created namespace fresh", "namespace fresh already exists"}},
		{name: "delete_project", op: "delete_project",
			arrange: twice(func(s *storage.FSGitStorage) string {
				in := DeleteProjectInput{Namespace: "ns", ProjectName: "p"}
				res, out, _ := DeleteProjectHandler(s)(superUser, nil, in)
				return said(res, RenderDeleteProject(in, out))
			}, nil),
			want: [2]string{"deleted ns/p", "refused: failed to delete project: project not found: ns/p"}},
		{name: "delete_namespace", op: "delete_namespace",
			arrange: twice(func(s *storage.FSGitStorage) string {
				in := DeleteNamespaceInput{Namespace: "gone"}
				res, out, _ := DeleteNamespaceHandler(s)(superUser, nil, in)
				return said(res, RenderDeleteNamespace(in, out))
			}, func(t *testing.T, s *storage.FSGitStorage, _ string) {
				_, err := s.CreateNamespace("gone")
				require.NoError(t, err)
			}),
			want: [2]string{"deleted namespace gone", "refused: failed to delete namespace: namespace not found: gone"}},
		{name: "namespace_recover drop_missing", op: "drop_missing",
			arrange: twice(recoverNS("drop_missing", "p"), func(t *testing.T, _ *storage.FSGitStorage, dir string) {
				require.NoError(t, os.RemoveAll(filepath.Join(dir, "ns", "p")))
			}),
			want: [2]string{"Dropped missing project ns/p from the managed set", "nothing to drop: ns/p is not in the managed set"}},
		{name: "namespace_recover clean_orphaned", op: "clean_orphaned",
			arrange: twice(recoverNS("clean_orphaned", "stray"), func(t *testing.T, _ *storage.FSGitStorage, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ns", "@stray.project.db"), nil, 0o644))
			}),
			want: [2]string{"Cleaned orphaned siblings for ns/stray", "nothing to clean: ns/stray has no orphaned databases"}},
		{name: "namespace_recover adopt project", op: "adopt",
			arrange: twice(recoverNS("adopt", "foreign"), foreign("foreign")),
			want:    [2]string{"Adopted ns/foreign into the managed set", "nothing to adopt: ns/foreign is already managed"}},
		{name: "namespace_recover adopt namespace", op: "adopt",
			arrange: twice(recoverNS("adopt", ""), foreign("foreign")),
			want:    [2]string{"adopted ns/foreign", "nothing to adopt: namespace ns and its projects are already managed"}},
		// A delete beside a move or a rename: one of the two finds the project gone, the
		// project that survives is never called deleted, and grants go only with what went.
		beside("rename_project held, delete_project of the old name", "rename_project", renameProject, deleteProject,
			[2]string{"renamed ns/p -> ns/q", noSuchProject}, nil, []string{"ns/q"}),
		beside("delete_project held, rename_project", "delete_project", deleteProject, renameProject,
			[2]string{"deleted ns/p", "refused: failed to rename project: " + storage.ErrProjectNotFound.Error()}, []string{"ns/p"}, nil),
		beside("move_project held, delete_project of the old name", "move_project", moveProject, deleteProject,
			[2]string{"moved ns/p -> other/p", noSuchProject}, nil, []string{"other/p"}),
		beside("delete_project held, move_project", "delete_project", deleteProject, moveProject,
			[2]string{"deleted ns/p", "refused: failed to move project: " + storage.ErrProjectNotFound.Error()}, []string{"ns/p"}, nil),
		beside("rename_namespace held, delete_project in the old namespace", "rename_namespace", renameNamespace("ns", "nt"), deleteProject,
			[2]string{"renamed namespace ns -> nt", noSuchProject}, nil, []string{"nt/p"}),
		beside("delete_namespace held, rename_namespace", "delete_namespace", deleteNamespace("other"), renameNamespace("other", "else"),
			[2]string{"deleted namespace other", `refused: failed to rename namespace: namespace "other" is not managed`}, []string{"other"}, nil),
		{name: "restore_file_at_version", op: "write",
			arrange: func(t *testing.T, s *storage.FSGitStorage, dir string) (func() string, func() string) {
				seedA(t, s, dir)
				require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
				history, err := s.GetHistory(context.Background(), "ns", "p", "a.md", 1)
				require.NoError(t, err)
				first := history[0].Hash
				require.NoError(t, s.WriteFile("ns", "p", "a.md", "two\n"))
				// The held write puts the old content back; the restore to it then finds it there.
				return func() string { return writeA(s, "one\n") }, func() string {
					in := RestoreFileAtVersionInput{Namespace: "ns", ProjectName: "p", Path: "a.md", CommitHash: first}
					res, out, _ := RestoreFileAtVersionHandler(s)(superUser, nil, in)
					answer := said(res, RenderRestoreFile(in, out))
					before, _, _ := strings.Cut(answer, ": already matches")
					return before
				}
			},
			want:  [2]string{"replaced a.md", "unchanged a.md"},
			after: fileIs("one\n")},
		{name: "write_file", op: "write",
			arrange: func(t *testing.T, s *storage.FSGitStorage, dir string) (func() string, func() string) {
				seedA(t, s, dir)
				two := func() string { return writeA(s, "two\n") }
				return two, two
			},
			want: [2]string{"replaced a.md", "unchanged a.md"}},
		{name: "patch_file", op: "write",
			arrange: func(t *testing.T, s *storage.FSGitStorage, dir string) (func() string, func() string) {
				seedA(t, s, dir)
				return func() string {
						in := PatchFileInput{Namespace: "ns", ProjectName: "p", Path: "a.md", OldString: "one", NewString: "one"}
						res, out, _ := PatchFileHandler(s)(superUser, nil, in)
						return said(res, RenderPatchFile(in, out))
					},
					func() string { return writeA(s, "one\ntwo\n") }
			},
			want:  [2]string{"unchanged a.md", "replaced a.md"},
			after: fileIs("one\ntwo\n")},
	}
}

func TestAResultSaysWhatTheStoreDidUnderItsLock(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAResultSaysWhatTheStoreDidUnderItsLock")()
	for _, c := range decisions() {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{})
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })
			require.NoError(t, s.CreateProject("ns", "p"))
			first, second := c.arrange(t, s, dir)

			held, release := make(chan struct{}), make(chan struct{})
			only := make(chan struct{}, 1)
			only <- struct{}{}
			s.SetDecidedHook(func(op, _ string) {
				if op != c.op {
					return
				}
				select {
				case <-only: // the first decision is held
					close(held)
					<-release
				default:
				}
			})
			run := func(call func() string) <-chan string {
				out := make(chan string, 1)
				go func() { out <- call() }()
				return out
			}
			a := run(first)
			<-held
			b := run(second)
			// The second call is now either waiting for the held call's lock or, where there is no
			// lock, finished. Which of the two is observed, never assumed from a delay; the poll
			// only paces the looking.
			var secondSaid string
			finished := false
			for !finished && s.BlockedDecisions() == 0 {
				select {
				case secondSaid = <-b:
					finished = true
				case <-time.After(time.Millisecond): // DERIVED: paces the looking; nothing is decided by it
				}
			}
			close(release)
			firstSaid := <-a
			if !finished {
				secondSaid = <-b
			}
			assert.Equal(t, c.want, [2]string{firstSaid, secondSaid}, "what the held call and the second said")
			if c.after != nil {
				c.after(t, dir)
			}
		})
	}
}
