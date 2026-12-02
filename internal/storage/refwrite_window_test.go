package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The cause behind TestRefRewriteRace_GetHistoryAndListFilesSince and
// TestRecoveryUnderConcurrentReads (opt-in, repetition, SHOKA_RACE_REPRO=1): go-git advanced a
// ref by opening the live file with O_TRUNC and then writing it, so for a window the ref was an
// empty file and a read that resolved it then failed ("reference not found") or saw no history.
// Every ref write now goes through writeRefAtomic (temp file + rename), so the live ref holds a
// whole hash at every moment. This test holds the window - after the new hash is written, before
// the rename - and reads the live file there: deterministic, one run, no concurrency, and part
// of the default suite. (The opt-in tests stay as the end-to-end soak over the public APIs.)
func TestWriteRefAtomic_TheLiveRefIsNeverEmptyBetweenOldAndNew(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWriteRefAtomic_TheLiveRefIsNeverEmptyBetweenOldAndNew")()
	dir := t.TempDir()
	ref := plumbing.ReferenceName("refs/heads/master")
	oldH := plumbing.NewHash("1111111111111111111111111111111111111111")
	newH := plumbing.NewHash("2222222222222222222222222222222222222222")
	if err := writeRefAtomic(dir, ref, oldH); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, gitDirName, "refs", "heads", "master")

	var seen string
	refWriteBeforeRename = func() {
		b, err := os.ReadFile(live)
		if err != nil {
			t.Errorf("the live ref could not be read inside the write window: %v", err)
			return
		}
		seen = string(b)
	}
	t.Cleanup(func() { refWriteBeforeRename = nil })

	if err := writeRefAtomic(dir, ref, newH); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(seen) != oldH.String() {
		t.Fatalf("inside the write window the live ref held %q, want the old hash %s whole (an empty file here is the O_TRUNC race)", seen, oldH)
	}
	b, _ := os.ReadFile(live)
	if strings.TrimSpace(string(b)) != newH.String() {
		t.Fatalf("after the write the live ref holds %q, want %s", b, newH)
	}
}
