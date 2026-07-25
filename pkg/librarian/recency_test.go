package librarian

import (
	"testing"
	"time"
)

// hitAt builds a hit with a YYYY-MM-DD filename-prefix date (the primary date source).
func hitAt(date string) Hit { return Hit{Path: "reports/" + date + "-doc.md"} }

func TestDateLabel(t *testing.T) {
	// Filename prefix wins over the commit time (a freshly-ingested dated doc is
	// committed "now", but its filename date is what it means).
	h := Hit{Path: "reports/2026-07-19-x.md", Modified: time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)}
	if got := DateLabel(h); got != "2026-07-19" {
		t.Errorf("filename should win: got %q, want 2026-07-19", got)
	}
	// No filename date → fall back to the commit time.
	h2 := Hit{Path: "docs/stack.md", Modified: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)}
	if got := DateLabel(h2); got != "2026-03-04" {
		t.Errorf("commit-time fallback: got %q, want 2026-03-04", got)
	}
	// Neither → "".
	if got := DateLabel(Hit{Path: "docs/stack.md"}); got != "" {
		t.Errorf("unknown date: got %q, want empty", got)
	}
}

// TestRecencySlotSwap pins the §2.3 bound rule: fire only when a hit outside the top
// readN is STRICTLY newer than every hit within it; otherwise do nothing.
func TestRecencySlotSwap(t *testing.T) {
	newestPath := "reports/2026-12-31-doc.md"

	// (1) Fires: the newest is outside the top-3 and strictly newer → swapped into the
	// last auto-read slot (index readN-1 = 2); exactly one slot moves.
	t.Run("fires when strictly newer outside top", func(t *testing.T) {
		a := []Hit{hitAt("2026-01-01"), hitAt("2026-01-02"), hitAt("2026-01-03"), {Path: newestPath}}
		if got := recencySlotSwap(a, 3); got != 2 {
			t.Fatalf("promoted index = %d, want 2", got)
		}
		if a[2].Path != newestPath {
			t.Errorf("last auto-read slot = %q, want the newest %q", a[2].Path, newestPath)
		}
		// The displaced doc moved to the newest's old position (a genuine swap, one slot).
		if a[3].Path != "reports/2026-01-03-doc.md" {
			t.Errorf("displaced doc = %q, want the old slot-2 doc", a[3].Path)
		}
	})

	// (2) Does NOT fire when the newest is already within the top slots.
	t.Run("no fire when newest already in top", func(t *testing.T) {
		a := []Hit{{Path: newestPath}, hitAt("2026-01-02"), hitAt("2026-01-03"), hitAt("2026-06-01")}
		before := append([]Hit(nil), a...)
		if got := recencySlotSwap(a, 3); got != -1 {
			t.Errorf("promoted = %d, want -1 (newest already read)", got)
		}
		for i := range a {
			if a[i] != before[i] {
				t.Errorf("order changed at %d: %q", i, a[i].Path)
			}
		}
	})

	// (3) Does NOT fire when dates are equal (not strictly newer).
	t.Run("no fire on equal dates", func(t *testing.T) {
		a := []Hit{hitAt("2026-05-01"), hitAt("2026-05-01"), hitAt("2026-05-01"), hitAt("2026-05-01")}
		if got := recencySlotSwap(a, 3); got != -1 {
			t.Errorf("promoted = %d, want -1 (equal dates)", got)
		}
	})

	// (4) Does NOT fire when dates are unknown (no filename prefix, no commit time).
	t.Run("no fire on unknown dates", func(t *testing.T) {
		a := []Hit{{Path: "docs/a.md"}, {Path: "docs/b.md"}, {Path: "docs/c.md"}, {Path: "docs/d.md"}}
		if got := recencySlotSwap(a, 3); got != -1 {
			t.Errorf("promoted = %d, want -1 (unknown dates)", got)
		}
	})

	// (5) No-op when there is nothing outside the top slots.
	t.Run("no fire when nothing outside top", func(t *testing.T) {
		a := []Hit{hitAt("2026-01-01"), hitAt("2026-12-31")}
		if got := recencySlotSwap(a, 3); got != -1 {
			t.Errorf("promoted = %d, want -1 (readN >= len)", got)
		}
	})
}
