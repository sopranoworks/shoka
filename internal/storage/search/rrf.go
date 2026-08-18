package search

import "sort"

// rrfK is reciprocal-rank fusion's damping constant, at its conventional 60.
const rrfK = 60

// rrfWeight is what one input contributes for a key it ranks at position i. It is the
// whole of the arithmetic, in one place, so the two fusions below cannot drift: the
// candidate fusion, and FuseRanks, which carries nothing but an order.
func rrfWeight(i int) float64 { return 1.0 / float64(rrfK+i+1) }

// rrfBefore is the fused ORDER: score descending, then key ascending. Also one place,
// for the same reason — and the tie-break is by key rather than by input position so
// that fusing a with b and b with a agree wherever the scores do.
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

	fused := make([]Candidate, 0, len(merged))
	seen := make(map[string]struct{}, len(merged))
	for _, it := range merged {
		if _, dup := seen[it.Key()]; dup {
			// The merge rule, applied: this is b's copy of a key the receiver already
			// contributed, and the receiver's entry — with the summed score — stands.
			continue
		}
		seen[it.Key()] = struct{}{}
		// The fused candidate is the admitted one with a new evaluation. Its key and
		// its chunk are carried over untouched, which is what keeps this a re-emission
		// of something the gate made rather than a second way to make one.
		f := it
		f.eval = scores[it.Key()]
		fused = append(fused, f)
	}
	return in.reEmitted(fused), nil
}

// FuseRanks fuses two ORDERINGS OF KEYS and returns the fused order.
//
// # Why this exists rather than a set
//
// Its caller — the answer's ordering, outside this package — has no candidates and
// never had any. It has a merged result set and two of its score columns, and what it
// needs is the order those two columns agree on. An ordering of paths names no part of
// a document and cannot be made to, so it is not candidates and this does not pretend
// otherwise.
//
// # What is shared with the candidate fusion, and what is not
//
// Shared: rrfK, rrfWeight and rrfBefore — the constant, the arithmetic and the order.
// Those are the three things that can silently disagree.
//
// Not shared: the merge itself, because the elements are not the same thing. The
// candidate fusion has to decide WHICH copy of a key survives and re-emit a candidate
// with the fused score. Here there is only a key, so a key present in both inputs is
// one entry and there is nothing to choose.
func FuseRanks(a, b []string) []string {
	scores := make(map[string]float64, len(a)+len(b))
	for i, k := range a {
		scores[k] += rrfWeight(i)
	}
	for i, k := range b {
		scores[k] += rrfWeight(i)
	}
	out := make([]string, 0, len(scores))
	for k := range scores {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		return rrfBefore(scores[out[i]], scores[out[j]], out[i], out[j])
	})
	return out
}
