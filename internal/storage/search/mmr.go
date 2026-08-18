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
// this is where carrying one is required — at the moment it is needed, of the
// candidates it is needed of, rather than as a property of the SET they are in.
//
// That is the change: the requirement used to be a set-level guarantee, which forced
// two candidate types and a conversion between them, and the conversion is what the
// caller was performing from material it had accumulated on the side. Requiring it
// here costs one error return and removes the second type entirely.
//
// It is not the 8cb435c failure returning. That was a vector-search ADMISSION rule
// applied over a whole search, which stopped a file the index did not yet hold from
// being found at all. Nothing is admitted or refused here: a set MMR cannot diversify
// is reported to its caller intact, and the caller — ToCvec — is the one place that
// decides what to do about it.
//
// # The parameters are arguments, not constants
//
// lambda and n are arguments precisely because they will be varied by measurement
// later, and a constant would mean editing code to do it. M — how many candidates
// MMR is given — is the receiver's length, which is the field's seat count and is not
// this function's to narrow.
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

	// The redundancy term is about to be computed, so every candidate must have
	// something to compute it from. Asked once, before selection, of the whole set:
	// a partial answer — some rounds measured, some silently scored zero — is worse
	// than either outcome, because it is a diversification that reports having
	// happened.
	for _, it := range c.items {
		if it.chunk.Vector() == nil {
			return C{}, fmt.Errorf("%w: %q cannot be measured for redundancy", ErrNilVector, it.Key())
		}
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
// Every candidate here carries a vector — MMR checked the whole set before selection
// began — so the only error left is a width disagreement between two of them, which
// is a property of the pair and is skipped rather than made to fit. The selected set
// is never empty when this is called, because MMR takes its first pick without
// consulting it.
func maxSelectedSimilarity(c Candidate, selected []Candidate) float64 {
	best := 0.0
	for i, s := range selected {
		sim, cerr := document.Cosine(c.chunk, s.chunk)
		if cerr != nil {
			continue
		}
		if i == 0 || sim > best {
			best = sim
		}
	}
	return best
}
