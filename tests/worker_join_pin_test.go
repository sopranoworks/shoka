package tests

// A test that starts a store's vector worker over t.TempDir() owes the worker's stop and join before the
// directory is removed, or os.RemoveAll races its write ("unlinkat .../ns: directory not empty" - CI's first
// run, 2026-12-02). The join exists (storage.WaitVectorWorkerStopped) and so does one place that does it for a
// test outside internal/storage (storagetest.StartVectorWorker) and one for a test inside it (joinAtCleanup).
// This pin reads every test file and fails on a start that bypasses them, so the next test added does not
// have to remember. It reads files; nothing is started.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestNoTestStartsTheVectorWorkerWithoutTheJoin(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoTestStartsTheVectorWorkerWithoutTheJoin")()
	root := ".."
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "e2e-artifacts", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		// The opt-in diagnostics (*_diag_test.go) are read like every other file: a race is not left in a test because
		// the test is not in CI's selection.
		if !strings.HasSuffix(rel, "_test.go") ||
			// The pin itself, and the helpers' own definitions.
			rel == "tests/worker_join_pin_test.go" || strings.HasPrefix(rel, "internal/storage/storagetest/") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := strings.Split(string(b), "\n")
		inStorage := strings.HasPrefix(rel, "internal/storage/") && !strings.Contains(strings.TrimPrefix(rel, "internal/storage/"), "/")
		for i, l := range lines {
			if !strings.Contains(l, ".StartVectorWorker(") || strings.HasPrefix(strings.TrimSpace(l), "//") {
				continue
			}
			checked++
			switch {
			case strings.Contains(l, "storagetest.StartVectorWorker("):
				// the helper outside internal/storage
			case inStorage:
				// in-package: the join is the next line (joinAtCleanup), or the file waits for the worker's stop itself.
				next := ""
				for j := i + 1; j < len(lines) && j <= i+2; j++ {
					next += lines[j]
				}
				if !strings.Contains(next, "joinAtCleanup(") && !strings.Contains(string(b), "WaitVectorWorkerStopped(") {
					t.Errorf("%s:%d starts the vector worker and neither joins it at cleanup (joinAtCleanup) nor waits for its stop: %s", rel, i+1, strings.TrimSpace(l))
				}
			default:
				// A start on a context the test keeps because it cancels the worker itself (a measurement that stops
				// it so nothing runs beside it) is followed by storagetest.JoinAtCleanup; a function with no
				// *testing.T (dmCapture) is followed, within a few lines, by its own deferred WaitVectorWorkerStopped.
				next := ""
				for j := i + 1; j < len(lines) && j <= i+12; j++ {
					next += lines[j] + "\n"
				}
				if !strings.Contains(next, "storagetest.JoinAtCleanup(") && !strings.Contains(next, "WaitVectorWorkerStopped(") {
					t.Errorf("%s:%d starts the vector worker directly; use storagetest.StartVectorWorker(t, s, interval), which cancels and joins it before the temp dir is removed: %s", rel, i+1, strings.TrimSpace(l))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 40 {
		t.Fatalf("the pin found only %d starts; it is not reading the tree it claims to", checked)
	}
}
