package tools

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
)

func newRestoreStorage(t *testing.T) *storage.FSGitStorage {
	t.Helper()
	dir, err := os.MkdirTemp("", "shoka-tools-restore-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatal(err)
	}
	return s
}

func commitOf(t *testing.T, s *storage.FSGitStorage, path, content string) string {
	t.Helper()
	if _, err := s.Write(context.Background(), "", "ns", "proj", path, content, nil); err != nil {
		t.Fatal(err)
	}
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL did not drain")
	}
	hist, err := s.GetHistory("ns", "proj", path, 0)
	if err != nil || len(hist) == 0 {
		t.Fatalf("history: %v", err)
	}
	return hist[0].Hash
}

// The handler reports restored:true on a real restore and no_change:true on the
// idempotent no-op, so a caller can distinguish them.
func TestRestoreFileAtVersionHandler_RestoredThenNoOp(t *testing.T) {
	s := newRestoreStorage(t)
	v1 := commitOf(t, s, "a.md", "first")
	_ = commitOf(t, s, "a.md", "second")
	h := RestoreFileAtVersionHandler(s)

	// Restore to v1 → restored.
	res, out, err := h(context.Background(), nil, RestoreFileAtVersionInput{
		Namespace: "ns", ProjectName: "proj", Path: "a.md", CommitHash: v1,
	})
	if err != nil || (res != nil && res.IsError) {
		t.Fatalf("unexpected error: err=%v res=%+v", err, res)
	}
	if !out.Restored || out.NoChange {
		t.Fatalf("expected Restored, got %+v", out)
	}
	if out.ETag == "" {
		t.Error("expected an etag on restore")
	}
	s.WaitForWAL(10 * time.Second)

	// Restore to v1 again → now current already matches → no_change.
	_, out2, err := h(context.Background(), nil, RestoreFileAtVersionInput{
		Namespace: "ns", ProjectName: "proj", Path: "a.md", CommitHash: v1,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out2.Restored || !out2.NoChange {
		t.Fatalf("expected NoChange, got %+v", out2)
	}
}

// A missing commit yields a clear error result, not a panic or a silent success.
func TestRestoreFileAtVersionHandler_MissingCommit(t *testing.T) {
	s := newRestoreStorage(t)
	_ = commitOf(t, s, "a.md", "x")
	h := RestoreFileAtVersionHandler(s)

	res, out, err := h(context.Background(), nil, RestoreFileAtVersionInput{
		Namespace: "ns", ProjectName: "proj", Path: "a.md",
		CommitHash: "0000000000000000000000000000000000000000",
	})
	if err != nil {
		t.Fatalf("handler returned transport error: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected an error result for a missing commit, got %+v", res)
	}
	if out.Restored || out.NoChange {
		t.Fatalf("a failed restore must report neither Restored nor NoChange: %+v", out)
	}
}

// A required-field omission is rejected.
func TestRestoreFileAtVersionHandler_Validation(t *testing.T) {
	s := newRestoreStorage(t)
	h := RestoreFileAtVersionHandler(s)
	res, _, _ := h(context.Background(), nil, RestoreFileAtVersionInput{ProjectName: "proj", Path: "a.md"})
	if res == nil || !res.IsError {
		t.Fatalf("expected an error result when commit_hash is missing")
	}
}
