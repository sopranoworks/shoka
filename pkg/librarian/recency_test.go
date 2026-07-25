package librarian

import (
	"testing"
	"time"
)

// hitAt builds a hit with a YYYY-MM-DD filename-prefix date (the primary date source).
func hitAt(date string) Hit { return Hit{Path: "reports/" + date + "-doc.md"} }

// hitDM builds a hit with a filename date AND a commit time (for same-day tie-breaks).
func hitDM(date string, mod time.Time) Hit {
	return Hit{Path: "reports/" + date + "-doc.md", Modified: mod}
}

func clock(h, m int) time.Time { return time.Date(2026, 7, 22, h, m, 0, 0, time.UTC) }

// TestHitLater pins the temporal comparator: filename DAY first (so commit time never
// overrides the day — the freshly-ingested-old-doc case), commit time as the same-day
// tie-break, strict on a true tie.
func TestHitLater(t *testing.T) {
	// Different days: the later DAY wins even when the older-dated doc has a NEWER
	// commit time (freshly-ingested old doc: old filename prefix, "now" commit).
	oldFileNewCommit := hitDM("2026-07-01", time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC))
	newFile := hitAt("2026-07-19")
	if HitLater(oldFileNewCommit, newFile) {
		t.Error("day must dominate: 2026-07-01 (new commit) must NOT be later than 2026-07-19")
	}
	if !HitLater(newFile, oldFileNewCommit) {
		t.Error("2026-07-19 must be later than 2026-07-01 regardless of commit time")
	}
	// Same day, distinct commit times: the later commit wins.
	if !HitLater(hitDM("2026-07-22", clock(2, 58)), hitDM("2026-07-22", clock(1, 49))) {
		t.Error("same day: 02:58 commit must be later than 01:49")
	}
	if HitLater(hitDM("2026-07-22", clock(1, 49)), hitDM("2026-07-22", clock(2, 58))) {
		t.Error("same day: 01:49 must NOT be later than 02:58")
	}
	// Same day, equal/zero commit: not later (strict — the bound).
	if HitLater(hitAt("2026-07-22"), hitAt("2026-07-22")) {
		t.Error("true tie (same day, zero commit) must NOT be later")
	}
}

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

	// (6) SAME-DAY with distinct commit times: the later-committed outsider fires even
	// though filename dates tie (the real Case 1 — verify 01:49 vs convert 02:58).
	t.Run("fires on same-day later commit", func(t *testing.T) {
		a := []Hit{
			hitDM("2026-07-22", clock(1, 49)), // stale, in top slots
			hitDM("2026-07-22", time.Time{}),
			hitDM("2026-07-22", time.Time{}),
			hitDM("2026-07-22", clock(2, 58)), // corrective, outside — later commit
		}
		if got := recencySlotSwap(a, 3); got != 2 {
			t.Fatalf("promoted index = %d, want 2 (same-day commit tie-break)", got)
		}
		if a[2].Modified != clock(2, 58) {
			t.Errorf("last auto-read slot did not get the later-committed corrective")
		}
	})

	// (7) SAME-DAY with equal/zero commit times: a true tie must NOT fire (bound).
	t.Run("no fire on same-day equal commit", func(t *testing.T) {
		a := []Hit{hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22")}
		if got := recencySlotSwap(a, 3); got != -1 {
			t.Errorf("promoted = %d, want -1 (same-day true tie, bound preserved)", got)
		}
	})
}
