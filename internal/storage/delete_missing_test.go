package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A delete of a path that is not there is a refusal with nothing written: no WAL entry, no commit, no
// deleted-log record.
func TestDelete_APathThatIsNotThereIsRefusedAndWritesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_APathThatIsNotThereIsRefusedAndWritesNothing")()
	s := newEmptyStorage(t)
	ctx := context.Background()
	if err := s.CreateProject("ns", "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(ctx, "", "ns", "p", "a.md", "one\n", nil); err != nil {
		t.Fatal(err)
	}
	if !s.WaitForWAL(WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}
	before, _ := s.GetHistory(context.Background(), "ns", "p", "", 100)

	err := s.Delete(ctx, "", "ns", "p", "nope.md", nil)
	if !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("Delete of a missing path = %v, want ErrFileNotFound", err)
	}
	if !s.WaitForWAL(WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}
	after, _ := s.GetHistory(context.Background(), "ns", "p", "", 100)
	if len(after) != len(before) {
		t.Fatalf("a refused delete made %d commit(s)", len(after)-len(before))
	}
	if d, _ := s.ListDeleted("ns", "p"); len(d) != 0 {
		t.Fatalf("a refused delete reached the deleted log: %+v", d)
	}
	// An if_match on a missing path is the same refusal, not a conflict.
	empty := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if err := s.Delete(ctx, "", "ns", "p", "nope.md", &empty); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("Delete of a missing path with if_match = %v, want ErrFileNotFound", err)
	}
}
