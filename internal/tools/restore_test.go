package tools

import (
	"context"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}
	hist, err := s.GetHistory(context.Background(), "ns", "proj", path, 0)
	if err != nil || len(hist) == 0 {
		t.Fatalf("history: %v", err)
	}
	return hist[0].Hash
}

// The handler reports restored:true on a real restore and no_change:true on the
// idempotent no-op, so a caller can distinguish them.
func TestRestoreFileAtVersionHandler_RestoredThenNoOp(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileAtVersionHandler_RestoredThenNoOp")()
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
	s.WaitForWAL(storage.WALDrainCeiling)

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
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileAtVersionHandler_MissingCommit")()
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
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileAtVersionHandler_Validation")()
	s := newRestoreStorage(t)
	h := RestoreFileAtVersionHandler(s)
	res, _, _ := h(context.Background(), nil, RestoreFileAtVersionInput{ProjectName: "proj", Path: "a.md"})
	if res == nil || !res.IsError {
		t.Fatalf("expected an error result when commit_hash is missing")
	}
}

// A stale if_match makes the restore handler report a conflict (isError + conflict:true
// + current_etag) — the same shape as write_file.
func TestRestoreFileAtVersionHandler_ConditionalConflict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileAtVersionHandler_ConditionalConflict")()
	s := newRestoreStorage(t)
	v1 := commitOf(t, s, "a.md", "first")
	_ = commitOf(t, s, "a.md", "second") // current is "second"; v1's content differs
	h := RestoreFileAtVersionHandler(s)

	stale := "0000000000000000000000000000000000000000000000000000000000000000"
	res, out, err := h(context.Background(), nil, RestoreFileAtVersionInput{
		Namespace: "ns", ProjectName: "proj", Path: "a.md", CommitHash: v1, IfMatch: &stale,
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected an error result for a stale if_match, got %+v", res)
	}
	if !out.Conflict || out.CurrentETag == "" {
		t.Fatalf("expected conflict:true + current_etag, got %+v", out)
	}
	if out.Restored || out.NoChange {
		t.Fatalf("a conflict must report neither restored nor no_change: %+v", out)
	}
}

// The revive handler surfaces a stale if_match as a conflict; the empty-content etag
// ('still deleted') lets it proceed.
func TestReviveFileHandler_Conditional(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReviveFileHandler_Conditional")()
	s := newRestoreStorage(t)
	if _, err := s.Write(context.Background(), "", "ns", "proj", "d.md", "body", nil); err != nil {
		t.Fatal(err)
	}
	s.WaitForWAL(storage.WALDrainCeiling)
	if err := s.DeleteFile("ns", "proj", "d.md"); err != nil {
		t.Fatal(err)
	}
	s.WaitForWAL(storage.WALDrainCeiling)
	h := ReviveFileHandler(s)

	// wrong if_match on a still-deleted file → conflict; current_etag is the absent etag.
	wrong := "deadbeef"
	res, out, err := h(context.Background(), nil, ReviveFileInput{
		Namespace: "ns", ProjectName: "proj", Path: "d.md", IfMatch: &wrong,
	})
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res == nil || !res.IsError || !out.Conflict || out.CurrentETag != etagAbsent {
		t.Fatalf("expected conflict with current_etag=etagAbsent, got res=%+v out=%+v", res, out)
	}

	// correct 'still deleted' etag → revives.
	ea := etagAbsent
	res2, out2, err := h(context.Background(), nil, ReviveFileInput{
		Namespace: "ns", ProjectName: "proj", Path: "d.md", IfMatch: &ea,
	})
	if err != nil || (res2 != nil && res2.IsError) {
		t.Fatalf("conditional revive with the absent etag should succeed: err=%v res=%+v", err, res2)
	}
	if !out2.Revived {
		t.Fatalf("expected revived:true, got %+v", out2)
	}
}
