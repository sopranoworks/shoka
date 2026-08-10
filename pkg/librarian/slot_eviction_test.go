package librarian

// The slot spends the oldest seat, not the last one (2026-08-07).
//
// Measured failure: on `rohrpost Order ID` the slot promoted a 2026-07-24 report about
// event plumbing into slot 3 and evicted `reports/2026-07-22-unify-order-id-minting-complete.md`
// — the document that settles the question, and the NEWEST hit inside the top N, which is
// the very hit the promotion's own comparison had just used as its bar. Ten of ten cold
// runs then answered from the superseded investigation.
//
// These pin the rule and, as importantly, pin BOTH rules that were rejected: each has a
// case here that it would fail.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEvict_NeverTheNewestInsideTheTopN is the property the fix exists for, and it holds
// as a consequence rather than as a special case: the oldest and the newest are the same
// hit only when nothing is older than anything else.
func TestEvict_NeverTheNewestInsideTheTopN(t *testing.T) {
	// The measured shape of `rohrpost Order ID`: two old directives, then the corrective,
	// then a newer off-topic report just inside the relevance band.
	// Distinct paths, because two hits sharing a generated name cannot be told apart in
	// the assertions below.
	old1 := hitSim("2026-07-20", 0.646)
	old1.Path = "directives/2026-07-20-verify-create-order-parent-authorization.md"
	old2 := hitSim("2026-07-20", 0.640)
	old2.Path = "directives/2026-07-20-fix-create-order-parent-scope.md"
	corrective := hitSim("2026-07-22", 0.644)
	corrective.Path = "reports/2026-07-22-unify-order-id-minting-complete.md"
	thief := hitSim("2026-07-24", 0.638)
	thief.Path = "reports/2026-07-24-adopt-rohrpostlink-event-struct-complete.md"
	a := []Hit{old1, old2, corrective, thief}

	got := recencySlotSwap(a, 3, nil, nil)
	require.GreaterOrEqual(t, got, 0, "the promotion itself is unchanged and must still fire")
	assert.Equal(t, 1, got, "it spends the oldest evictable seat, not the last one")

	var paths []string
	for i := 0; i < 3; i++ {
		paths = append(paths, a[i].Path)
	}
	assert.Contains(t, paths, corrective.Path,
		"the corrective — the newest inside the top N — must survive the promotion")
	assert.Contains(t, paths, thief.Path, "and the promoted document is read")
	assert.NotContains(t, paths, old2.Path, "the oldest evictable hit is what was given up")
}

// TestEvict_TheTopRelevanceHitIsInviolable: something has to be, or a recency award could
// delete the single best answer the ranking found.
func TestEvict_TheTopRelevanceHitIsInviolable(t *testing.T) {
	// Index 0 is the OLDEST here, so an unguarded "evict the oldest" would take it.
	best := hitSim("2026-01-01", 0.99)
	a := []Hit{best, hitSim("2026-06-01", 0.98), hitSim("2026-07-01", 0.97), hitSim("2026-12-31", 0.96)}

	got := recencySlotSwap(a, 3, nil, nil)
	require.GreaterOrEqual(t, got, 0)
	assert.NotEqual(t, 0, got, "index 0 is never spent")
	assert.Equal(t, best.Path, a[0].Path)
	assert.Equal(t, 1, got, "so it takes the oldest of the remainder")
}

// TestEvict_NoTemporalInformationKeepsTheOldSeat: with equal days and no commit times
// there is no oldest, and the rule degrades to what it replaced — the lowest-ranked seat —
// rather than to an arbitrary one.
func TestEvict_NoTemporalInformationKeepsTheOldSeat(t *testing.T) {
	same := func() Hit { return hitDM("2026-07-22", time.Time{}) }
	a := []Hit{hitDM("2026-07-22", clock(1, 49)), same(), same(), hitDM("2026-07-22", clock(2, 58))}
	assert.Equal(t, 2, recencySlotSwap(a, 3, nil, nil),
		"a temporal tie keeps the lowest-ranked seat, which is the previous behaviour")
}

// TestEvict_TheAcceptanceShapeBothRejectedRulesBreak is the case that decided the design.
//
// It is 8a241c7's acceptance shape: older on-topic background in the top slots, the stale
// document at the last top slot, and the corrective just outside — slightly LESS relevant,
// which is why it needs a slot at all.
//
//   - "Never promote something less relevant than what it evicts" declines here, because
//     the corrective is less relevant than every hit it could displace. The corrective is
//     never read and the slot is useless for the one job it has.
//   - "Decline when the evictee would be the newest inside the top N" also declines here,
//     because the stale document at index 2 IS the newest inside the top N. Same outcome.
//
// Evicting the oldest reads the corrective AND keeps the stale document it corrects, which
// is the separate 2026-08-06 §5.3 item 2 defect closing as a side effect.
func TestEvict_TheAcceptanceShapeBothRejectedRulesBreak(t *testing.T) {
	bg0 := hitSim("2026-07-21", 0.980)
	bg0.Path = "reports/2026-07-21-minting-background-0.md"
	bg1 := hitSim("2026-07-21", 0.980)
	bg1.Path = "reports/2026-07-21-minting-background-1.md"
	stale := hitDM("2026-07-22", clock(1, 49))
	stale.Similarity = sim(0.980)
	stale.Path = "reports/2026-07-22-investigate-minting-complete.md"
	corrective := hitDM("2026-07-22", clock(2, 58))
	corrective.Similarity = sim(0.930)
	corrective.Path = "reports/2026-07-22-unify-minting-complete.md"
	a := []Hit{bg0, bg1, stale, corrective}

	// Precondition, so the case cannot pass for the wrong reason: the stale document IS
	// the newest inside the top N, and it sits at the seat the old rule would have spent.
	topBest := 0
	for i := 1; i < 3; i++ {
		if HitLater(a[i], a[topBest]) {
			topBest = i
		}
	}
	require.Equal(t, 2, topBest, "precondition: the newest inside the top N is at the last seat")

	got := recencySlotSwap(a, 3, nil, nil)
	require.GreaterOrEqual(t, got, 0, "the slot must still fire — declining is what both rejected rules do")
	assert.Equal(t, 1, got)

	var paths []string
	for i := 0; i < 3; i++ {
		paths = append(paths, a[i].Path)
	}
	assert.Contains(t, paths, corrective.Path, "the corrective is auto-read — the job the slot exists for")
	assert.Contains(t, paths, stale.Path,
		"and what it corrects is still read, so the correction is legible as a correction")
}

// TestEvict_PromotionDecisionIsUnchanged: this work moves the seat, not the award. Every
// bound on WHETHER to promote is the same, so a rule that quietly stopped firing would
// show up here.
func TestEvict_PromotionDecisionIsUnchanged(t *testing.T) {
	t.Run("declines when the newest is already inside", func(t *testing.T) {
		a := []Hit{hitAt("2026-12-31"), hitAt("2026-01-02"), hitAt("2026-01-03"), hitAt("2026-06-01")}
		assert.Equal(t, -1, recencySlotSwap(a, 3, nil, nil))
	})
	t.Run("declines on a true tie", func(t *testing.T) {
		a := []Hit{hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22"), hitAt("2026-07-22")}
		assert.Equal(t, -1, recencySlotSwap(a, 3, nil, nil))
	})
	t.Run("declines when the candidate is out of the relevance band", func(t *testing.T) {
		a := []Hit{hitSim("2026-01-01", 0.80), hitSim("2026-01-02", 0.79),
			hitSim("2026-01-03", 0.78), hitSim("2026-12-31", 0.50)}
		assert.Equal(t, -1, recencySlotSwap(a, 3, nil, nil),
			"the band is untouched by this change")
	})
	t.Run("still exactly one displacement", func(t *testing.T) {
		a := []Hit{hitAt("2026-01-01"), hitAt("2026-01-02"), hitAt("2026-01-03"),
			hitAt("2026-12-30"), hitAt("2026-12-31")}
		before := append([]Hit(nil), a...)
		got := recencySlotSwap(a, 3, nil, nil)
		require.GreaterOrEqual(t, got, 0)
		moved := 0
		for i := range a {
			if a[i] != before[i] {
				moved++
			}
		}
		assert.Equal(t, 2, moved, "a swap moves exactly two positions — one slot in, one out")
	})
}

// TestSlotEvictee_IsOnlyAboutRecency exercises the chooser directly, including the shapes
// the swap cannot reach.
func TestSlotEvictee_IsOnlyAboutRecency(t *testing.T) {
	a := []Hit{hitAt("2026-05-05"), hitAt("2026-01-01"), hitAt("2026-09-09")}
	assert.Equal(t, 1, SlotEvictee(a, 3), "the oldest, regardless of rank")

	b := []Hit{hitAt("2026-01-01"), hitAt("2026-09-09"), hitAt("2026-05-05")}
	assert.Equal(t, 2, SlotEvictee(b, 3), "index 0 is excluded even when it is oldest")

	// readN of 1 leaves nothing evictable but index 0, which is excluded; fall back to
	// the seat the caller asked for rather than returning something out of range.
	c := []Hit{hitAt("2026-01-01"), hitAt("2026-12-31")}
	assert.Equal(t, 0, SlotEvictee(c, 1))
}
