package search

import (
	"fmt"
	"sort"
)

// rrfK is reciprocal-rank fusion's damping constant, at its conventional 60.
const rrfK = 60

// rrfWeight is what one input contributes for a key it ranks at position i. It is the
// whole of the arithmetic, and there is now exactly one fusion in this repository that
// reads it — C.RRF, over candidates. FuseRanks, which fused two orderings of KEYS for
// the merged-set ordering outside this package, went with that ordering: nothing joins
// two result sets by path any more, so nothing has two score columns to fuse.
func rrfWeight(i int) float64 { return 1.0 / float64(rrfK+i+1) }

// rrfBefore is the fused ORDER: score descending, then key ascending. The tie-break is
// by key rather than by input position so that fusing a with b and b with a agree
// wherever the scores do.
func rrfBefore(si, sj float64, ki, kj string) bool {
	if si != sj {
		return si > sj
	}
	return ki < kj
}

// RRF fuses two rankings of one field's candidates and produces one.
//
//	score(d) = Σ over the inputs that rank d of  1 / (rrfK + rank(d) + 1)
//
// The two inputs are not on a comparable scale — a cosine lives in [0,1] and a BM25
// score is unbounded — which is the whole reason fusion is by RANK. Each input's own
// order is its ranking; nothing here re-sorts an input.
//
// It reads a key's POSITION and nothing else. No vector is touched, none is required,
// and the ones the candidates carry are passed through unread.
//
// # RRF(∅, X) = X, and it is arithmetic
//
// An empty input contributes no term to any key's sum, so every key's score is the one
// weight its own position in X earned it: 1/(rrfK+i+1), which is strictly decreasing
// in i. The fused order is therefore X's order, member for member, and the fused set
// is X's members — with no branch, no special case for an empty side and no fallback
// path. That is what makes a search that could not embed ToClex rather than a damaged
// ToCvec: the same expression, evaluated with nothing on one side.
//
// # Two fields never meet
//
// A fusion of two different questions' candidates has no meaning: their evaluations
// were made in different worlds and their ranks answer different questions. A set from
// another field is refused, and the receiver comes back unchanged — this is the one
// place two C's meet, so it is the one place that has to decide.
//
// # A key present in both inputs
//
// It gets one entry whose score is the sum of its two reciprocal ranks — that is what
// fusion means — and the CANDIDATE kept is the receiver's. The rule is positional and
// not value-derived on purpose: a rule like "the higher-ranked input's" would make the
// fused set's contents depend on which retrieval happened to measure a document
// better, and a later MMR over that set would then compute redundancy against a chunk
// chosen by the ranking it is about to change.
//
// Order is fused score descending, then key ascending.
func (c C) RRF(b C) (C, error) {
	if c.q.in.corpus != nil && b.q.in.corpus != nil && !c.sameField(b) {
		return c, ErrDifferentField
	}
	// Whose field the fused set belongs to. There is no choice being made here: the
	// two are the same field or the call was already refused, and the only reason to
	// look is that a zero C has no field to give. Nothing about the ARITHMETIC below
	// is conditional — an empty side is fused, not special-cased, which is what makes
	// RRF(∅, X) = X a consequence rather than a branch.
	in := c
	if in.q.in.corpus == nil {
		in = b
	}

	scores := make(map[string]float64, c.Len()+b.Len())
	for i, it := range c.items {
		scores[it.Key()] += rrfWeight(i)
	}
	for i, it := range b.items {
		scores[it.Key()] += rrfWeight(i)
	}

	// The receiver first, so a shared key's candidate is the receiver's: b's copy is
	// the one skipped below.
	merged := make([]Candidate, 0, c.Len()+b.Len())
	merged = append(merged, c.items...)
	merged = append(merged, b.items...)
	sort.SliceStable(merged, func(i, j int) bool {
		ki, kj := merged[i].Key(), merged[j].Key()
		return rrfBefore(scores[ki], scores[kj], ki, kj)
	})

	// The set the fusion is made in, opened at what its two sides could bring. That is
	// the rule C.Then's merge is under and it is here for the same reason: a merge that
	// refused something an input already held would be a second bound, applied by
	// whichever side happened to be the receiver. Both halves are opened at the same
	// width and each hands on all of it — MMR's selection, then what MMR declined — so
	// the sum is what a fusion of two disjoint halves holds and an overlap only makes
	// it smaller. Neither side may be the fused set's own bound, and neither may write
	// one: a set's seats are fixed where it is opened.
	out := in.q.candidates(c.seats+b.seats, in.bound)
	// EITHER side's overflow travels with the fusion. A half that refused a seat had a
	// candidate rank outside it, and that is what the mark says — so neither half is
	// privileged and neither is skipped: a cosine overflow and a term overflow are the
	// same fact about the same answer, and the fusion is where the two meet.
	//
	// This line used to read `out.cut = in.cut` — the RECEIVER's alone, which on this
	// path is the meaning half — and the comment beside it called that deliberate, "for
	// the door's diagnostic rather than for a reader". It was wrong against the
	// specification twice over: it dropped the term half's overflow outright, and it
	// treated a pool's overflow as something no reader needs. A reader does need it.
	// That is the fact that says the answer was drawn from what fitted rather than from
	// the corpus, and it is what narrowing the question acts on.
	out.cut = c.cut || b.cut
	// The fusion's coverage is whichever input MEASURED one. It is the term half in
	// every case this path builds — the meaning half runs no term instrument — and
	// `in` is the meaning half, so taking the receiver's own would drop it.
	out.cov = c.cov.or(b.cov)
	seen := make(map[string]struct{}, len(merged))
	for _, it := range merged {
		if _, dup := seen[it.Key()]; dup {
			// The merge rule, applied: this is b's copy of a key the receiver already
			// contributed, and the receiver's entry — with the summed score — stands.
			continue
		}
		seen[it.Key()] = struct{}{}
		// The fused candidate is the admitted one with a new evaluation. Its chunk is
		// carried over untouched and goes back through the GATE, exactly as C.Then's
		// merge does: the fused set holds nothing this package's one entry did not
		// admit, and the new evaluation is given where every evaluation is given.
		if err := out.admit(it.chunk, scores[it.Key()]); err != nil {
			return C{}, fmt.Errorf("search: fused candidate %q: %w", it.Key(), err)
		}
	}
	return out, nil
}
