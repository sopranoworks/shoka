package librarian

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Relevance-constrained recency (2026-08-06).
//
// The slot used to take the newest dated hit outside the top-N regardless of whether it
// was about the question, so every widening of retrieval was a regression: measured over
// 12 real queries as the pool grew, off-query promotions went 4 -> 8 -> 8 -> 8, and on the
// reproduction pair the slot went to a report about adopting an event struct while the
// document that corrected the answer fell out of the auto-read set entirely.
//
// These pin the constraint in BOTH directions — that a newer but relevance-distant
// document no longer wins, and that the conditions which must not be read as "irrelevant"
// still behave as they did.

func sim(v float64) *float64 { return &v }

// hitSim builds a dated hit carrying a cosine.
func hitSim(date string, s float64) Hit {
	h := hitAt(date)
	h.Similarity = sim(s)
	return h
}

// TestSlot_RelevanceDistantNewerDocumentNoLongerWins is the defect, with the numbers the
// reproduction pair actually produced: best hit 0.727, the corrective 0.719, the document
// that stole the slot 0.571 while being two days newer.
func TestSlot_RelevanceDistantNewerDocumentNoLongerWins(t *testing.T) {
	corrective := hitSim("2026-07-22", 0.719)
	corrective.Path = "reports/2026-07-22-unify-order-id-minting-complete.md"
	thief := hitSim("2026-07-24", 0.571)
	thief.Path = "reports/2026-07-24-adopt-rohrpostlink-event-struct-complete.md"

	a := []Hit{hitSim("2026-07-20", 0.727), hitSim("2026-07-21", 0.710), hitSim("2026-07-19", 0.725),
		corrective, thief}

	require.Equal(t, 2, slotSwap(a, 3, nil), "the slot must still fire — a competitive newer document exists")
	assert.Equal(t, corrective.Path, a[2].Path,
		"the slot must go to the newest RELEVANCE-COMPETITIVE document, not the newest document")
}

// TestSlot_LexicalPresenceWouldNotHaveCaught it records why the first choice was rejected:
// the thief carries a BM25 score too (6.81 against the corrective's 8.58), so a
// presence test cannot separate them. Kept as a test so the rejected design is not
// quietly reintroduced.
func TestSlot_LexicalPresenceWouldNotHaveCaughtIt(t *testing.T) {
	corrective := hitSim("2026-07-22", 0.719)
	corrective.Lexical = sim(8.58)
	thief := hitSim("2026-07-24", 0.571)
	thief.Lexical = sim(6.81)

	assert.NotNil(t, thief.Lexical, "the off-query document IS in the BM25 result set")
	top, measured := SlotSimilarityTop([]Hit{hitSim("2026-07-20", 0.727), corrective, thief})
	require.True(t, measured)
	assert.True(t, SlotEligible(corrective, top, measured))
	assert.False(t, SlotEligible(thief, top, measured),
		"cosine separates what term presence does not")
}

// TestSlot_UnmeasuredIsUnconstrained is the safety property. A corpus with no semantic
// half reports every hit with a nil Similarity, which is byte-identical to "nothing was
// close enough" — so an unmeasured search must not silently switch the slot off.
func TestSlot_UnmeasuredIsUnconstrained(t *testing.T) {
	a := []Hit{hitAt("2026-01-01"), hitAt("2026-01-02"), hitAt("2026-01-03"), hitAt("2026-12-31")}
	top, measured := SlotSimilarityTop(a)
	assert.False(t, measured, "precondition: nothing in this set carries a cosine")
	assert.True(t, SlotEligible(a[3], top, measured))

	// It still FIRES — that is the property. Where it lands is SlotEvictee's business:
	// the oldest evictable slot, which here is index 1.
	got := slotSwap(a, 3, nil)
	require.GreaterOrEqual(t, got, 0,
		"an unmeasured semantic half must leave the slot firing exactly as it was")
	assert.Equal(t, "reports/2026-12-31-doc.md", a[got].Path)
	assert.Equal(t, "reports/2026-01-03-doc.md", a[2].Path,
		"and the newest hit inside the top N is not what it spends")
}

// TestSlot_UnscoredInAScoredSetIsIneligible pins the cost named in SlotEligible's doc: a
// freshly written document with no stored vector yet cannot win the slot until the
// embedder catches up.
func TestSlot_UnscoredInAScoredSetIsIneligible(t *testing.T) {
	fresh := hitAt("2026-12-31") // newest, but no vector yet
	a := []Hit{hitSim("2026-01-01", 0.80), hitSim("2026-01-02", 0.79), hitSim("2026-01-03", 0.78), fresh}

	assert.Equal(t, -1, slotSwap(a, 3, nil),
		"an unscored document in a scored set cannot be shown competitive, so it declines")
}

// TestSlot_BandBoundary pins the constant's edges rather than trusting them, INCLUDING the
// float-representation case that a precomputed floor gets wrong: 0.80 - 0.10 is
// 0.7000000000000001, so a document exactly one band below the best must be admitted by the
// gap comparison even though it would fail a floor comparison. This test failed against the
// floor form and is the reason the rule compares the gap.
func TestSlot_BandBoundary(t *testing.T) {
	set := []Hit{hitSim("2026-01-01", 0.80)}
	top, measured := SlotSimilarityTop(set)
	require.True(t, measured)
	assert.InDelta(t, 0.80, top, 1e-12, "top is the best cosine in the set, not a floor")

	assert.True(t, SlotEligible(hitSim("2026-12-31", 0.70), top, measured),
		"exactly one band below the best is IN (0.80-0.10 is not representable as 0.70)")
	assert.False(t, SlotEligible(hitSim("2026-12-31", 0.699), top, measured), "beyond the band is out")
}

// TestSlot_FloorIsRelativeToTheSet: the same absolute cosine is eligible against a weak
// result set and ineligible against a strong one. That is the point of a relative band —
// cosines are not comparable across queries.
func TestSlot_FloorIsRelativeToTheSet(t *testing.T) {
	cand := hitSim("2026-12-31", 0.60)

	weakFloor, ok1 := SlotSimilarityTop([]Hit{hitSim("2026-01-01", 0.65), cand})
	strongFloor, ok2 := SlotSimilarityTop([]Hit{hitSim("2026-01-01", 0.95), cand})
	require.True(t, ok1)
	require.True(t, ok2)

	assert.True(t, SlotEligible(cand, weakFloor, ok1), "0.60 is competitive when the best is 0.65")
	assert.False(t, SlotEligible(cand, strongFloor, ok2), "0.60 is not competitive when the best is 0.95")
}

// TestSlot_BarIsNotConstrained: the newest hit INSIDE the top readN is the bar a candidate
// must clear, not a candidate itself. It counts whether or not it is relevance-competitive
// — "everything already being read is at least this recent" is true regardless.
func TestSlot_BarIsNotConstrained(t *testing.T) {
	// The bar is a relevance-DISTANT document dated later than the competitive candidate
	// outside the top slots.
	a := []Hit{hitSim("2026-01-01", 0.90), hitSim("2026-01-02", 0.89), hitSim("2026-12-31", 0.20),
		hitSim("2026-06-01", 0.88)}
	assert.Equal(t, -1, slotSwap(a, 3, nil),
		"an already-read document that is newer still bars promotion, competitive or not")
}

// TestSlot_EligibilityStillRequiresADate keeps the pre-existing precondition: no date
// signal, no slot — whatever the cosine says.
func TestSlot_EligibilityStillRequiresADate(t *testing.T) {
	undated := Hit{Path: "docs/stack.md", Similarity: sim(0.99)}
	assert.False(t, SlotEligible(undated, 0.5, true))
	assert.False(t, SlotEligible(undated, 0, false))

	dated := Hit{Path: "docs/stack.md", Similarity: sim(0.99),
		Modified: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
	assert.True(t, SlotEligible(dated, 0.5, true), "a commit time is a date signal too")
}

// TestSlot_SameDayTieBreakSurvivesTheConstraint: 9887848's commit-time tie-break is the
// thing this must not break. Two same-day documents, both competitive, the corrective
// committed later — it still wins.
func TestSlot_SameDayTieBreakSurvivesTheConstraint(t *testing.T) {
	stale := hitDM("2026-07-22", clock(1, 49))
	stale.Similarity = sim(0.786)
	corrective := hitDM("2026-07-22", clock(2, 58))
	corrective.Similarity = sim(0.763) // lower relevance, later commit — it must still win
	filler := hitDM("2026-07-22", time.Time{})
	filler.Similarity = sim(0.798)

	a := []Hit{stale, filler, filler, corrective}
	got := slotSwap(a, 3, nil)
	require.GreaterOrEqual(t, got, 0)
	assert.Equal(t, clock(2, 58), a[got].Modified,
		"the same-day commit-time tie-break must survive the relevance constraint")
}

// TestTheSlotDeclinesTheRelevanceDistantNewest is one half of an asymmetry decided on
// 2026-08-10: the slot SUBSTITUTES and is strict, while a truncation DELETES and stays
// permissive. A corrective document retrieved semantically but far from the best hit must
// survive a cut — dropping it is unrecoverable — and must not win a read place, because
// promoting it evicts a relevance hit from one of only three.
//
// The truncation half is no longer here to assert against. It moved into the ranking
// (internal/storage/search.C.keptAdditions, and its pin
// TestTheAnswerKeepsTheNewestDocumentWhenItCuts), where the cut is; what stays here is
// the strict half, over the same set, so the disagreement is still written down at one
// of its two ends.
func TestTheSlotDeclinesTheRelevanceDistantNewest(t *testing.T) {
	distant := hitSim("2026-12-31", 0.20) // newest, nowhere near the best cosine
	all := []Hit{hitSim("2026-01-01", 0.90), hitSim("2026-01-02", 0.89), hitSim("2026-01-03", 0.88),
		hitSim("2026-01-04", 0.87), distant}

	// The slot still fires, for the in-band 2026-01-04 document; what it must never do
	// is spend a read place on the distant one.
	a := append([]Hit(nil), all...)
	promoted := slotSwap(a, 3, nil)
	require.GreaterOrEqual(t, promoted, 0)
	assert.NotEqual(t, distant.Path, a[promoted].Path,
		"the relevance-distant newest must not win the slot")
}
