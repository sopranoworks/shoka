package ranking

import (
	"errors"
	"fmt"
)

// MMR's two argument errors. Both are programming errors rather than data
// conditions, and both are returned rather than clamped: a lambda of 1.7 is not a
// request for 1.0, it is a caller that has lost track of what it is asking for, and
// silently answering a different question is how a sweep ends up reporting a curve
// it never measured.
var (
	// ErrLambdaOutOfRange is a lambda outside [0, 1] — including NaN, which the
	// range test rejects because NaN compares false against both bounds.
	ErrLambdaOutOfRange = errors.New("ranking: lambda is outside [0, 1]")
	// ErrNegativeN is n < 0. Zero is legal and means "every candidate"; see MMR.
	ErrNegativeN = errors.New("ranking: n is negative")
)

// MMR returns a new set holding this set's candidates in maximal-marginal-relevance
// selection order.
//
//	MMR(Dᵢ) = λ · Sim(Dᵢ, Q) − (1 − λ) · max Sim(Dᵢ, Dⱼ)     for Dⱼ ∈ selected
//
// Sim(Dᵢ, Q) is the candidate's Relevance, already on this set's own scale.
// Sim(Dᵢ, Dⱼ) is the cosine between the two candidates' vectors, which every
// candidate has because Add would not have admitted one without.
//
// # The parameters are arguments, not constants
//
// lambda and n are arguments precisely because they will be varied by measurement
// later, and a constant would mean editing code to do it. M — how many candidates
// MMR is given — is the receiver's length, which is the caller's decision about how
// wide its half retrieved and is not this function's to narrow.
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
// everything, at which point MMR only permutes. Cost is n × len(receiver)
// similarity computations at worst, not len(receiver)²/2, because selection stops.
//
// # lambda = 1
//
// At lambda = 1 the penalty term is multiplied by zero, so it cannot affect the
// result — and it is not computed. Go evaluates both operands of a multiplication
// regardless of a zero multiplier, and the implementation this replaces paid
// roughly nine thousand cosines per search for a term it then discarded. Here the
// score collapses to a monotone function of Relevance, so the selection IS the
// receiver's own order truncated at n, and it is taken directly.
//
// That is also why nothing in this package sorts: the receiver's order is the
// half's own ranking, including how the half broke its own ties, and MMR preserves
// that decision rather than making a second one. A caller whose receiver is in
// relevance order — which is what both of Shoka's halves produce — gets exactly
// what the greedy loop would have produced anyway.
func (c VectorSearchCandidates) MMR(lambda float64, n int) (VectorSearchCandidates, error) {
	if !(lambda >= 0 && lambda <= 1) {
		return VectorSearchCandidates{}, fmt.Errorf("%w: %v", ErrLambdaOutOfRange, lambda)
	}
	if n < 0 {
		return VectorSearchCandidates{}, fmt.Errorf("%w: %d", ErrNegativeN, n)
	}

	picks := n
	if picks == 0 || picks > len(c.items) {
		picks = len(c.items)
	}

	if lambda == 1 {
		return rebuild(c.items[:picks])
	}

	taken := make([]bool, len(c.items))
	selected := make([]candidate, 0, picks)
	for len(selected) < picks {
		best := -1
		var bestScore float64
		for i := range c.items {
			if taken[i] {
				continue
			}
			if len(selected) == 0 {
				// Nothing is selected, so every penalty is zero and the scores are a
				// monotone function of relevance. The receiver's order is the half's
				// own ranking, so its first entry IS the top-ranked candidate: taken
				// unconditionally, at every lambda.
				best = i
				break
			}
			score := lambda*c.items[i].relevance - (1-lambda)*maxSelectedSimilarity(c.items[i], selected)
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
	return rebuild(selected)
}

// maxSelectedSimilarity is the redundancy term: the LARGEST cosine between this
// candidate and anything already selected.
//
// There is no "does this candidate have a vector" question here, and there must
// never be one again. Add answered it. The selected set is never empty when this is
// called — MMR takes its first pick without consulting it — so the loop always runs
// at least once and the result is always a computed cosine rather than an initial
// value that survived.
func maxSelectedSimilarity(c candidate, selected []candidate) float64 {
	best := 0.0
	for i, s := range selected {
		sim := cosine(c.vector, s.vector)
		if i == 0 || sim > best {
			best = sim
		}
	}
	return best
}

// rebuild emits already-validated candidates as a new set THROUGH Add, so that the
// single-entry-point property is literal rather than a convention: items is
// appended in one function in this package and this is not it.
//
// Re-validating candidates that were validated on the way in is deliberate
// redundancy at a cost of O(len × dims) per operation. It is what makes the claim
// checkable by a parser instead of by review, and every operation in this package
// pays it for the same reason.
//
// The error is impossible for input drawn from an existing set — same width, same
// finiteness, same non-zero norm, and keys unique because the source set's were —
// and is returned rather than dropped because "impossible" is a claim about today's
// callers, not a property of the code.
func rebuild(items []candidate) (VectorSearchCandidates, error) {
	var out VectorSearchCandidates
	for _, it := range items {
		if err := out.Add(it.key, it.relevance, it.vector); err != nil {
			return VectorSearchCandidates{}, err
		}
	}
	return out, nil
}
