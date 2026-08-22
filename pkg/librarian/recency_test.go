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

// The parse's own table has moved to pkg/doctime (TestTheNameIsReadInEveryFormTheRuleAccepts)
// along with the parse: this package no longer implements the rule, it calls it. What
// stays here is what this package DOES with the rule's answer — TestDateLabel below,
// and TestHitLater above.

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
	// Neither → "": a name with no date AND a record that cannot place it. This is
	// the rule's third state reaching the label, and it is not the same as a zero
	// day — nothing is rendered at all, which is what every caller branches on
	// (recencySlotSwap's "no fire on unknown dates", the annotation's blank).
	if got := DateLabel(Hit{Path: "docs/stack.md"}); got != "" {
		t.Errorf("unknown date: got %q, want empty", got)
	}
	// And a name the parse REJECTS is dateless for this purpose too, so the record
	// still answers: an implausible date is step 2's cue, not a label.
	h3 := Hit{Path: "reports/2026-77-99-note.md", Modified: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)}
	if got := DateLabel(h3); got != "2026-03-04" {
		t.Errorf("implausible filename date must fall through to the record: got %q, want 2026-03-04", got)
	}
}

// TestRecencySlotSwap pins the §2.3 bound rule: fire only when a hit outside the top
// readN is STRICTLY newer than every hit within it; otherwise do nothing.
//
// No hit here carries a Similarity, which is exactly the condition under which the
// relevance constraint stands aside — so these keep testing what they were written to
// test, unchanged, and the constraint gets its own tests in slot_relevance_test.go.
func TestRecencySlotSwap(t *testing.T) {
	newestPath := "reports/2026-12-31-doc.md"

	// (1) Fires: the newest is outside the top-3 and strictly newer → swapped into the
	// last auto-read slot (index readN-1 = 2); exactly one slot moves.
	t.Run("fires when strictly newer outside top", func(t *testing.T) {
		a := []Hit{hitAt("2026-01-01"), hitAt("2026-01-02"), hitAt("2026-01-03"), {Path: newestPath}}
		// The slot lands on the OLDEST auto-read place it may take (index 0 is never
		// taken), not on the lowest-ranked one — see SlotEvictee. Here that is index 1,
		// dated 2026-01-02.
		got := slotSwap(a, 3, nil)
		if got != 1 {
			t.Fatalf("promoted index = %d, want 1 (the oldest evictable slot)", got)
		}
		if a[got].Path != newestPath {
			t.Errorf("promoted slot = %q, want the newest %q", a[got].Path, newestPath)
		}
		// The displaced doc moved to the newest's old position (a genuine swap, one slot).
		if a[3].Path != "reports/2026-01-02-doc.md" {
			t.Errorf("displaced doc = %q, want the oldest evictable doc", a[3].Path)
		}
		// And the point of the change: the newest hit INSIDE the top N survives.
		if a[2].Path != "reports/2026-01-03-doc.md" {
			t.Errorf("slot 2 = %q, want the newest inside the top N to be untouched", a[2].Path)
		}
	})

	// (2) Does NOT fire when the newest is already within the top slots.
	t.Run("no fire when newest already in top", func(t *testing.T) {
		a := []Hit{{Path: newestPath}, hitAt("2026-01-02"), hitAt("2026-01-03"), hitAt("2026-06-01")}
		before := append([]Hit(nil), a...)
		if got := slotSwap(a, 3, nil); got != -1 {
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
		if got := slotSwap(a, 3, nil); got != -1 {
			t.Errorf("promoted = %d, want -1 (equal dates)", got)
		}
	})

	// (4) Does NOT fire when dates are unknown (no filename prefix, no commit time).
	t.Run("no fire on unknown dates", func(t *testing.T) {
		a := []Hit{{Path: "docs/a.md"}, {Path: "docs/b.md"}, {Path: "docs/c.md"}, {Path: "docs/d.md"}}
		if got := slotSwap(a, 3, nil); got != -1 {
			t.Errorf("promoted = %d, want -1 (unknown dates)", got)
		}
	})

	// (5) No-op when there is nothing outside the top slots.
	t.Run("no fire when nothing outside top", func(t *testing.T) {
		a := []Hit{hitAt("2026-01-01"), hitAt("2026-12-31")}
		if got := slotSwap(a, 3, nil); got != -1 {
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
		// All three top hits share a day; the two evictable ones share a zero commit
		// time, so they are temporally tied and SlotEvictee keeps the lowest-ranked of
		// the tied set — index 2, which is what this always did.
		got := slotSwap(a, 3, nil)
		if got != 2 {
			t.Fatalf("promoted index = %d, want 2 (same-day commit tie-break)", got)
		}
		if a[got].Modified != clock(2, 58) {
			t.Errorf("the promoted slot did not get the later-committed corrective")
		}
	})

	// (7) SAME-DAY with equal/zero commit times: a true tie must NOT fire (bound).
	t.Run("no fire on same-day equal commit", func(t *testing.T) {
		a := []Hit{hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22")}
		if got := slotSwap(a, 3, nil); got != -1 {
			t.Errorf("promoted = %d, want -1 (same-day true tie, bound preserved)", got)
		}
	})
}

// slotSwap is the recency slot as these tests read it: the read set the slot chooses
// (recencySlotReads), projected back onto the list as the in-place swap it replaced, so
// every assertion below can go on asking "which place was spent, and who is in it now".
//
// The production path does NOT swap — a consumer that permuted the ranking's order is
// exactly what this change removed. What it does is read `reads` in order, and this
// helper is the same fact written as a permutation.
func slotSwap(a []Hit, readN int, served func(string) bool) int {
	for i, idx := range recencySlotReads(a, readN, served) {
		if idx != i {
			a[i], a[idx] = a[idx], a[i]
			return i
		}
	}
	return -1
}
