package librarian

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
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
	defer testspan.Open(t, testspan.Assert, "TestHitLater")()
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
	defer testspan.Open(t, testspan.Assert, "TestDateLabel")()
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

// The §2.3 bound rule itself — which rows are read, which place a promotion spends, and
// the relevance band that decides who may take one — is no longer this package's. It is
// pkg/search.C.reading (2026-08-22 §2b), and its tests moved with it
// (pkg/search/reading_test.go): a rule that must not spend a place the JUDGE
// won has to be able to see what the judge promoted, and a Hit does not carry that.
//
// What stays here is what this package still decides about a document's time — TestHitLater
// and TestDateLabel above — which the annotation reads and which the rule, on the other
// side of the boundary, reads through the corpus instead.
