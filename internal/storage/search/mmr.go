package search

import (
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// MMR's two argument errors. Both are programming errors rather than data
// conditions, and both are returned rather than clamped: a lambda of 1.7 is not a
// request for 1.0, it is a caller that has lost track of what it is asking for, and
// silently answering a different question is how a sweep ends up reporting a curve
// it never measured.
var (
	// ErrLambdaOutOfRange is a lambda outside [0, 1] — including NaN, which the
	// range test rejects because NaN compares false against both bounds.
	ErrLambdaOutOfRange = errors.New("search: lambda is outside [0, 1]")
	// ErrNegativeN is n < 0. Zero is legal and means "every candidate"; see MMR.
	ErrNegativeN = errors.New("search: n is negative")
)

// MMR returns a new set holding this set's candidates in maximal-marginal-relevance
// selection order.
//
//	MMR(Dᵢ) = λ · Sim(Dᵢ, Q) − (1 − λ) · max Sim(Dᵢ, Dⱼ)     for Dⱼ ∈ selected
//
// Sim(Dᵢ, Q) is the candidate's evaluation, already on the scale whatever produced it
// used. Sim(Dᵢ, Dⱼ) is the cosine between the two candidates' vectors.
//
// # Where the vector requirement lives, and why it is here
//
// This is the only place in the path a cosine is computed between two candidates, so
// this is where carrying one is asked for — at the moment it is needed, of the PAIR it
// is needed of, rather than as a property of the SET they are in. A set-level guarantee
// forced two candidate types and a conversion between them, and the conversion is what
// the caller was performing from material it had accumulated on the side.
//
// Nothing is admitted or refused here at all. A candidate no cosine can be taken of is
// selected or not selected on its relevance, like every other one; see "A candidate
// whose redundancy cannot be measured" below.
//
// # The parameters are arguments, not constants
//
// lambda and n are arguments precisely because they will be varied by measurement
// later, and a constant would mean editing code to do it. M — how many candidates
// MMR is given — is the receiver's length, which is the field's seat count and is not
// this function's to narrow.
//
// # A candidate whose redundancy cannot be measured
//
// It is not redundant. The penalty term is a MEASUREMENT — the largest cosine between
// this candidate and something already selected — and a candidate carrying no vector is
// one nothing has measured a resemblance for, so the honest penalty is the one the
// evidence supports: none. It is therefore never declined for resembling anything, which
// is the safe direction, because the alternative is dropping a document for a reason
// nobody could take.
//
// It used to refuse the whole set — one unmeasurable candidate, ErrNilVector, no
// selection at all. That was 8cb435c's shape returning by another door: the TERM half's
// candidates are located chunks, and a document the vector index does not yet hold is
// located at no position and carries no vector, so a single unindexed file in the corpus
// would have failed EVERY search the moment lambda left 1. The requirement is per PAIR,
// at the moment the pair is compared (maxSelectedSimilarity), and not a property of the
// set.
//
// What that costs is stated: such a candidate is compared at full relevance against
// candidates carrying a penalty, so it is preferred over a measurable near-duplicate. It
// is preferred for being novel as far as anything can tell, which is what the stage is
// for.
//
// # Selection
//
// Greedy and sequential. Each round scores every still-unselected candidate against
// the set selected SO FAR and takes the best, so a candidate that loses one round is
// not discarded — it is re-scored next round against a larger selected set and can
// win a later one. The penalty is max, not mean: one near-duplicate already selected
// is enough to make a candidate redundant, and a mean would dilute that away as the
// selected set grew.
//
// The first pick has an empty selected set, so its penalty term has nothing to
// measure and is zero for every candidate. The top-ranked candidate is therefore
// picked first at EVERY lambda, including 0.
//
// Selection stops at n; the remaining len(receiver) − n are not selected and are
// absent from the returned set. n == 0, and any n ≥ len(receiver), selects
// everything, at which point MMR only permutes.
//
// # lambda = 1
//
// At lambda = 1 the penalty term is multiplied by zero, so it cannot affect the
// result — and it is not computed, nor is any vector required, because there is no
// cosine to take. Go evaluates both operands of a multiplication regardless of a zero
// multiplier, and the implementation this replaces paid roughly nine thousand cosines
// per search for a term it then discarded. Here the score collapses to a monotone
// function of the evaluation, so the selection IS the receiver's own order truncated
// at n, and it is taken directly.
//
// That is also why nothing in this package sorts: the receiver's order is the
// retrieval's own ranking, including how it broke its own ties, and MMR preserves that
// decision rather than making a second one.
func (c C) MMR(lambda float64, n int) (C, error) {
	if !(lambda >= 0 && lambda <= 1) {
		return C{}, fmt.Errorf("%w: %v", ErrLambdaOutOfRange, lambda)
	}
	if n < 0 {
		return C{}, fmt.Errorf("%w: %d", ErrNegativeN, n)
	}

	picks := n
	if picks == 0 || picks > c.Len() {
		picks = c.Len()
	}

	if lambda == 1 {
		return c.reEmitted(c.head(picks)), nil
	}

	taken := make([]bool, c.Len())
	selected := make([]Candidate, 0, picks)
	for len(selected) < picks {
		best := -1
		var bestScore float64
		for i := range c.items {
			if taken[i] {
				continue
			}
			if len(selected) == 0 {
				// Nothing is selected, so every penalty is zero and the scores are a
				// monotone function of the evaluation. The receiver's order is the
				// retrieval's own ranking, so its first entry IS the top-ranked
				// candidate: taken unconditionally, at every lambda.
				best = i
				break
			}
			score := lambda*c.items[i].eval - (1-lambda)*maxSelectedSimilarity(c.items[i], selected)
			// Strict >, so a tie keeps the candidate that ranked higher in the
			// receiver's own order. Selection is then reproducible from the input
			// alone rather than from map or slice iteration accidents.
			if best < 0 || score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			break
		}
		taken[best] = true
		selected = append(selected, c.items[best])
	}
	return c.reEmitted(selected), nil
}

// maxSelectedSimilarity is the redundancy term: the LARGEST cosine between this
// candidate and anything already selected.
//
// A pair that cannot be measured — either side carrying no vector, or two vectors of
// different widths — is skipped rather than made to fit, and a candidate no pair could
// be measured for comes back at zero: no resemblance was found because none was taken.
// The selected set is never empty when this is called, because MMR takes its first pick
// without consulting it.
func maxSelectedSimilarity(c Candidate, selected []Candidate) float64 {
	best, measured := 0.0, false
	for _, s := range selected {
		sim, cerr := document.Cosine(c.chunk, s.chunk)
		if cerr != nil {
			// A pair one side of which carries no vector, or two vectors of
			// different widths. Neither is a resemblance that was measured and
			// found to be zero; it is a pair nothing measured, and it contributes
			// nothing to a MAXIMUM over measurements.
			continue
		}
		if !measured || sim > best {
			best, measured = sim, true
		}
	}
	return best
}
