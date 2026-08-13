package ranking

import "sort"

// K is reciprocal-rank fusion's damping constant, at its conventional 60. It is
// exported so storage's own fuseRRF — which fuses rankings of paths rather than of
// candidates, for the callers that have no halves to hand — can take its value from
// here rather than keep a second copy that could drift.
const K = 60

// RRF fuses two rankings into one.
//
//	score(d) = Σ over the inputs that rank d of  1 / (K + rank(d) + 1)
//
// The two inputs are not on a comparable scale — a cosine lives in [0,1] and a BM25
// score is unbounded — which is the whole reason fusion is by RANK. Each input's
// own order is its ranking; nothing here re-sorts an input.
//
// The result is a VectorSearchCandidates, so a fused ranking carries the same
// guarantee its inputs did and can be fed straight to MMR or Rerank without
// revalidation. Its Relevance is the FUSED SCORE, which is the only relevance the
// combined set has: neither input's scale survives the fusion, and putting one of
// them back would silently make the fused set comparable to one half and not the
// other.
//
// Order is fused score descending, then key ascending. The tie-break is by key and
// not by input position so that RRF(a, b) and RRF(b, a) agree wherever the scores do.
//
// # A key present in both inputs
//
// It gets one entry whose score is the sum of its two reciprocal ranks — that is
// what fusion means — and its VECTOR IS a's. The rule is positional and not
// value-derived on purpose: a rule like "the higher-ranked input's" or "the longer
// one's" would make the fused set's contents depend on which half happened to
// measure a document better, and a later MMR over that set would then compute
// redundancy against a vector chosen by the ranking it is about to change.
//
// In Shoka's flow the choice is not observable: both halves take a path's vector
// from the same chunk index by the same argmax against the same query vector, so
// for a shared key the two vectors are the same vector. The rule exists so that
// stops being a coincidence the code relies on without saying.
//
// # Why this cannot return an error
//
// Both inputs are already sets, so every candidate here is already admitted and
// there is nothing left to reject. Two conditions still have to be DECIDED, and both
// are decided here rather than discovered by a re-validation: a repeated key is the
// merge rule above, applied, and a width that disagrees with the fused set's is an
// entry left out rather than made to fit, because there is no width at which both
// halves are meaningful. Neither can leave the result invalid, so there is nothing
// for a caller to handle and the signature says so.
func RRF(a, b VectorSearchCandidates) VectorSearchCandidates {
	scores := make(map[string]float64, a.base.Len()+b.base.Len())
	for i, it := range a.base.items {
		scores[it.key] += 1.0 / float64(K+i+1)
	}
	for i, it := range b.base.items {
		scores[it.key] += 1.0 / float64(K+i+1)
	}

	// a first, so a shared key's vector is a's: b's copy is the one skipped below.
	merged := make([]candidate, 0, a.base.Len()+b.base.Len())
	merged = append(merged, a.base.items...)
	merged = append(merged, b.base.items...)
	sort.SliceStable(merged, func(i, j int) bool {
		si, sj := scores[merged[i].key], scores[merged[j].key]
		if si != sj {
			return si > sj
		}
		return merged[i].key < merged[j].key
	})

	fused := make([]candidate, 0, len(merged))
	seen := make(map[string]struct{}, len(merged))
	dims := 0
	for _, it := range merged {
		if _, dup := seen[it.key]; dup {
			// The merge rule, applied: this is b's copy of a key a already
			// contributed, and a's entry — with the summed score — stands.
			continue
		}
		if dims != 0 && len(it.vector) != dims {
			// Two inputs of different widths; see the doc comment.
			continue
		}
		seen[it.key] = struct{}{}
		dims = len(it.vector)
		// The fused candidate is the admitted one with a new score. Its key and its
		// vector are carried over untouched, which is what keeps this a re-emission
		// of something Add made rather than a second way to make one — see
		// fromAdmitted, and the anchor that enforces it.
		f := it
		f.relevance = scores[it.key]
		fused = append(fused, f)
	}
	return fromAdmitted(fused)
}
