package reposcaffold_test

import (
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/sopranoworks/shoka/pkg/reposcaffold"
)

func TestIsValidName(t *testing.T) {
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

func TestCreateDefaultBranchAndConfig(t *testing.T) {
	base := t.TempDir()
	res, err := reposcaffold.Create(base, "ns", "served", reposcaffold.Options{
		DefaultBranch: "main",
		Config: []reposcaffold.ConfigOption{
			{Section: "receive", Name: "denyCurrentBranch", Value: "updateInstead"},
		},
	})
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
	if head.Target() != plumbing.NewBranchReferenceName("main") {
		t.Fatalf("HEAD = %s, want refs/heads/main", head.Target())
	}
	cfg, err := repo.Config()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Raw.Section("receive").Option("denyCurrentBranch"); got != "updateInstead" {
		t.Fatalf("receive.denyCurrentBranch = %q, want updateInstead", got)
	}
}

func TestCreateInvalidName(t *testing.T) {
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
	base := t.TempDir()
	// Two real projects (create in non-lexicographic order to prove sorting).
	if _, err := reposcaffold.Create(base, "ns", "zeta", reposcaffold.Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := reposcaffold.Create(base, "ns", "alpha", reposcaffold.Options{}); err != nil {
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
	want := []string{"alpha", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v (lexicographic)", got, want)
		}
	}
}

func TestListProjectsMissingNamespace(t *testing.T) {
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
	base := t.TempDir()
	if _, err := reposcaffold.ListProjects(base, "bad/ns"); err == nil {
		t.Fatal("expected error for invalid namespace")
	}
}
