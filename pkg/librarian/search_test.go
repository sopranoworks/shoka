package librarian

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// fixtureCorpus builds the small on-disk corpus the search tests share:
//   - doc.md, guide/setup.md         — readable
//   - .git/config                    — ignored (default ".git/")
//   - .shoka.disposable              — ignored (injected ".shoka*")
//   - leak.txt -> <outside>/secret   — symlink leaf out of root (skipped)
//
// It returns the corpus root, the injected ignore patterns, and the secret
// string that must NEVER appear in any result.
func fixtureCorpus(t *testing.T) (root string, ignore []string, secret string) {
	t.Helper()
	root = t.TempDir()
	outside := t.TempDir()
	secret = "TOP-SECRET-DO-NOT-LEAK"

	writeFile(t, filepath.Join(root, "doc.md"), "# Doc\nThe capital fact is: the answer is 42.\n")
	mkdir(t, filepath.Join(root, "guide"))
	writeFile(t, filepath.Join(root, "guide", "setup.md"), "# Setup\nRun the server with --port.\n")
	mkdir(t, filepath.Join(root, ".git"))
	writeFile(t, filepath.Join(root, ".git", "config"), "[core]\n"+secret+"\n")
	writeFile(t, filepath.Join(root, ".shoka.disposable"), secret+"\n")
	writeFile(t, filepath.Join(outside, "secret.txt"), secret+"\n")

	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "leak.txt")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	}
	return root, []string{".shoka*"}, secret
}

// TestSearch_Security proves the search returns in-root hits with the text found in them, drops
// ignored/symlink/out-of-root hits, and never surfaces the secret - even though the secret
// lives in ignored files and an out-of-root symlink target that a naive grep would otherwise
// find.
func TestSearch_Security(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_Security")()
	root, ignore, secret := fixtureCorpus(t)
	// Add an in-root hit that mentions a unique token, on a known line.
	writeFile(t, filepath.Join(root, "guide", "topic.md"), "intro\nintro\nThe widget config lives here.\n")
	ctx := context.Background()

	found, err := Search(ctx, Request{Question: "widget config", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("search refused: %v", err)
	}
	var topic *Passage
	for i := range found.Passages {
		if found.Passages[i].Path == "guide/topic.md" {
			topic = &found.Passages[i]
		}
	}
	if topic == nil {
		t.Fatalf("search missed the in-root hit: %+v", found.Passages)
	}
	if !strings.Contains(topic.Text, "widget config") {
		t.Errorf("the row did not carry the text found: %q", topic.Text)
	}

	// Searching for the secret must surface NO hit (it lives only in ignored
	// files and an out-of-root symlink target - all guard-dropped).
	leak, err := Search(ctx, Request{Question: secret, Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for _, p := range leak.Passages {
		if strings.Contains(p.Text, secret) {
			t.Errorf("search leaked the secret: %+v", p)
		}
		for _, hidden := range []string{".git", ".shoka.disposable", "leak.txt"} {
			if strings.Contains(p.Path, hidden) {
				t.Errorf("search surfaced an ignored/symlink path %q: %+v", hidden, p)
			}
		}
	}
}

// TestSearch_ReadCut: the top results are read - the row carries the text found in the document
// - and the files beyond the read cut are listed with their snippet.
func TestSearch_ReadCut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_ReadCut")()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha.md"), "# Alpha\nThis document describes alpha features.\n")
	writeFile(t, filepath.Join(root, "beta.md"), "# Beta\nThis document describes beta features.\n")
	writeFile(t, filepath.Join(root, "gamma.md"), "# Gamma\nThis document describes gamma features.\n")
	writeFile(t, filepath.Join(root, "delta.md"), "# Delta\nThis document describes delta features.\n")

	found, err := Search(context.Background(), Request{Question: "describes", Root: root})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if len(found.Passages) != 4 {
		t.Fatalf("rows = %d, want the 4 documents", len(found.Passages))
	}
	read := 0
	for _, p := range found.Passages {
		if p.Status == ReferenceRead {
			read++
			if !strings.Contains(p.Text, "# ") {
				t.Errorf("a read row carries no document text: %q", p.Text)
			}
		}
	}
	if read != autoReadCount {
		t.Errorf("read rows = %d, want %d", read, autoReadCount)
	}
}
