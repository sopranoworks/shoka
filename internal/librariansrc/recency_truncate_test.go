package librariansrc

import (
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// TestRecencyPreservingTruncateSameDay pins the corpus-side half of the same-day
// tie-break: when several matches share a filename date and the LATEST-committed one
// sorts last in walk order (so a naive limit would truncate it), the commit-time
// comparator must preserve THAT document, not the first walk-order same-day match.
func TestRecencyPreservingTruncateSameDay(t *testing.T) {
	mk := func(name string, h, m int) librarian.Hit {
		return librarian.Hit{
			Path:     "reports/2026-07-22-" + name + ".md",
			Modified: time.Date(2026, 7, 22, h, m, 0, 0, time.UTC),
		}
	}
	all := []librarian.Hit{
		mk("a-stale", 1, 49),
		mk("b", 2, 0),
		mk("c", 2, 5),
		mk("d", 2, 15),
		mk("z-corrective", 2, 58), // latest commit, sorts last in walk order
	}
	got := recencyPreservingTruncate(all, 3)
	if len(got) != 3 {
		t.Fatalf("len=%d, want 3", len(got))
	}
	if last := got[len(got)-1]; last.Path != all[4].Path {
		t.Errorf("preserved last = %q, want the latest-committed same-day doc %q "+
			"(commit-time tie-break)", last.Path, all[4].Path)
	}
}
