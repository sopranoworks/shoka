package reposcaffold_test

import (
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/sopranoworks/shoka/pkg/reposcaffold"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestIsValidName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIsValidName")()
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"simple", "myproject", true},
		{"alnum-hyphen-underscore-dot", "My-Proj_2.0", true},
		{"digits", "123", true},
		{"max-len-100", string(make([]byte, 0)) + repeat("a", 100), true},
		{"empty", "", false},
		{"too-long-101", repeat("a", 101), false},
		{"dot", ".", false},
		{"dotdot", "..", false},
		{"leading-dot", ".hidden", false},
		{"leading-dot-git", ".git", false},
		{"git-suffix", "repo.git", false},
		{"slash", "a/b", false},
		{"backslash", "a\\b", false},
		{"space", "a b", false},
		{"at-sign", "a@b", false},
		{"unicode", "café", false},
		{"traversal", "..", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reposcaffold.IsValidName(c.in); got != c.want {
				t.Fatalf("IsValidName(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func repeat(s string, n int) string {
	out := make([]byte, 0, len(s)*n)
	for i := 0; i < n; i++ {
		out = append(out, s...)
	}
	return string(out)
}

func TestProjectPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProjectPath")()
	base := "/base"
	t.Run("joins", func(t *testing.T) {
		got, err := reposcaffold.ProjectPath(base, "ns", "proj")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(base, "ns", "proj"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("empty-namespace-defaults", func(t *testing.T) {
		got, err := reposcaffold.ProjectPath(base, "", "proj")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(base, reposcaffold.DefaultNamespace, "proj"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
	t.Run("invalid-namespace", func(t *testing.T) {
		if _, err := reposcaffold.ProjectPath(base, "bad/ns", "proj"); err == nil {
			t.Fatal("expected error for invalid namespace")
		}
	})
	t.Run("invalid-project", func(t *testing.T) {
		if _, err := reposcaffold.ProjectPath(base, "ns", ".."); err == nil {
			t.Fatal("expected error for invalid project")
		}
	})
	t.Run("traversal-blocked", func(t *testing.T) {
		if _, err := reposcaffold.ProjectPath(base, "..", "proj"); err == nil {
			t.Fatal("expected error for traversal namespace")
		}
	})
}

func TestCreateDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateDefault")()
	base := t.TempDir()
	res, err := reposcaffold.Create(base, "ns", "proj", reposcaffold.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.AlreadyExisted {
		t.Fatal("fresh create reported AlreadyExisted")
	}
	if want := filepath.Join(base, "ns", "proj"); res.Path != want {
		t.Fatalf("path %q, want %q", res.Path, want)
	}
	// A real, openable, non-bare repo exists.
	repo, err := git.PlainOpen(res.Path)
	if err != nil {
		t.Fatalf("PlainOpen: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Path, ".git")); err != nil {
		t.Fatalf("expected .git subdir (non-bare): %v", err)
	}
	// Default (no DefaultBranch option) leaves go-git's default HEAD.
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		t.Fatalf("read HEAD: %v", err)
	}
	if head.Target() != plumbing.NewBranchReferenceName("master") {
		t.Fatalf("default HEAD = %s, want refs/heads/master", head.Target())
	}
	if !reposcaffold.HasGitRepo(res.Path) {
		t.Fatal("HasGitRepo false for a freshly created repo")
	}
}

func TestCreateIdempotent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateIdempotent")()
	base := t.TempDir()
	if _, err := reposcaffold.Create(base, "ns", "proj", reposcaffold.Options{}); err != nil {
		t.Fatal(err)
	}
	res, err := reposcaffold.Create(base, "ns", "proj", reposcaffold.Options{})
	if err != nil {
		t.Fatalf("re-create errored: %v", err)
	}
	if !res.AlreadyExisted {
		t.Fatal("re-create did not report AlreadyExisted")
	}
}

func TestCreateBare(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateBare")()
	base := t.TempDir()
	res, err := reposcaffold.Create(base, "ns", "bareproj", reposcaffold.Options{Bare: true})
	if err != nil {
		t.Fatal(err)
	}
	// Bare: no .git subdir; the repo lives directly in the dir.
	if _, err := os.Stat(filepath.Join(res.Path, ".git")); !os.IsNotExist(err) {
		t.Fatalf("bare repo should have no .git subdir, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.Path, "HEAD")); err != nil {
		t.Fatalf("bare repo should have a top-level HEAD: %v", err)
	}
	if _, err := git.PlainOpen(res.Path); err != nil {
		t.Fatalf("PlainOpen bare: %v", err)
	}
}

// TestCreateBareWithDefaultBranch exercises GitCote's exact real call:
// Options{Bare: true, DefaultBranch: "main"} — a bare repo (no .git/ subdir)
// with HEAD repointed to refs/heads/main.
func TestCreateBareWithDefaultBranch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateBareWithDefaultBranch")()
	base := t.TempDir()
	res, err := reposcaffold.Create(base, "ns", "served", reposcaffold.Options{
		Bare:          true,
		DefaultBranch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bare layout: no .git subdir; HEAD sits directly in the project dir.
	if _, err := os.Stat(filepath.Join(res.Path, ".git")); !os.IsNotExist(err) {
		t.Fatalf("bare repo should have no .git subdir, stat err = %v", err)
	}
	repo, err := git.PlainOpen(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		t.Fatal(err)
	}
	if head.Target() != plumbing.NewBranchReferenceName("main") {
		t.Fatalf("HEAD = %s, want refs/heads/main", head.Target())
	}
}

// TestCreateNonBareWithDefaultBranch keeps DefaultBranch coverage on the
// non-bare path too (the option is independent of Bare).
func TestCreateNonBareWithDefaultBranch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateNonBareWithDefaultBranch")()
	base := t.TempDir()
	res, err := reposcaffold.Create(base, "ns", "wt", reposcaffold.Options{DefaultBranch: "trunk"})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := git.PlainOpen(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		t.Fatal(err)
	}
	if head.Target() != plumbing.NewBranchReferenceName("trunk") {
		t.Fatalf("HEAD = %s, want refs/heads/trunk", head.Target())
	}
}

// TestHasGitRepoBareAndNonBare is the §2 core: HasGitRepo must detect BOTH
// layouts and reject a garbage dir and a half-initialized one.
func TestHasGitRepoBareAndNonBare(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHasGitRepoBareAndNonBare")()
	base := t.TempDir()

	nonbare, err := reposcaffold.Create(base, "ns", "wt", reposcaffold.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !reposcaffold.HasGitRepo(nonbare.Path) {
		t.Fatal("HasGitRepo false for a non-bare repo")
	}

	bare, err := reposcaffold.Create(base, "ns", "bare", reposcaffold.Options{Bare: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reposcaffold.HasGitRepo(bare.Path) {
		t.Fatal("HasGitRepo false for a bare repo (bare-blind regression)")
	}

	// Garbage: a plain dir with an unrelated file.
	garbage := filepath.Join(base, "ns", "garbage")
	if err := os.MkdirAll(garbage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(garbage, "readme.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reposcaffold.HasGitRepo(garbage) {
		t.Fatal("HasGitRepo true for a garbage dir")
	}

	// Half-initialized: a lone HEAD file, no objects/refs.
	half := filepath.Join(base, "ns", "half")
	if err := os.MkdirAll(half, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(half, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reposcaffold.HasGitRepo(half) {
		t.Fatal("HasGitRepo true for a half-initialized dir (lone HEAD, no objects/refs)")
	}
}

func TestCreateInvalidName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateInvalidName")()
	base := t.TempDir()
	if _, err := reposcaffold.Create(base, "ns", "bad/name", reposcaffold.Options{}); err == nil {
		t.Fatal("expected error for invalid project name")
	}
	// Nothing should have been created.
	if _, err := os.Stat(filepath.Join(base, "ns")); !os.IsNotExist(err) {
		t.Fatalf("invalid create should not have made dirs, stat err = %v", err)
	}
}

func TestListProjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListProjects")()
	base := t.TempDir()
	// A non-bare and a BARE project (created in non-lexicographic order to prove
	// sorting). ListProjects must include the bare one — the bug this fixes was
	// that HasGitRepo was bare-blind, so ListProjects silently skipped it.
	if _, err := reposcaffold.Create(base, "ns", "zeta", reposcaffold.Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reposcaffold.Create(base, "ns", "alpha", reposcaffold.Options{Bare: true}); err != nil {
		t.Fatal(err)
	}
	nsPath := filepath.Join(base, "ns")
	// A dot-prefixed internal area — excluded.
	if err := os.MkdirAll(filepath.Join(nsPath, ".shoka-lostfound"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A repo-less leftover directory — excluded.
	if err := os.MkdirAll(filepath.Join(nsPath, "leftover"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A plain file — excluded.
	if err := os.WriteFile(filepath.Join(nsPath, "@ns.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := reposcaffold.ListProjects(base, "ns")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "zeta"} // alpha is bare, zeta is non-bare
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v (lexicographic, bare + non-bare)", got, want)
		}
	}
}

func TestListProjectsMissingNamespace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListProjectsMissingNamespace")()
	base := t.TempDir()
	got, err := reposcaffold.ListProjects(base, "nope")
	if err != nil {
		t.Fatalf("missing namespace should not error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %v, want empty", got)
	}
}

func TestListProjectsInvalidNamespace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListProjectsInvalidNamespace")()
	base := t.TempDir()
	if _, err := reposcaffold.ListProjects(base, "bad/ns"); err == nil {
		t.Fatal("expected error for invalid namespace")
	}
}
