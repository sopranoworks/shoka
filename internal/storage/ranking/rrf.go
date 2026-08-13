package ranking

import (
	"errors"
	"sort"
)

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
// Two Adds can refuse here. ErrDuplicateKey is not a refusal but the merge rule
// above, applied: b's copy of a shared key is skipped and a's stands.
// ErrDimensionMismatch means the two inputs came from indexes of different widths,
// which no single search can produce — one query vector, one index, one width — and
// if it ever did, the fused set keeps a's width and drops the entries that cannot
// live in it, because a set of two widths is not a set this package can rank.
// Neither case can leave the result invalid, so there is nothing for a caller to
// handle and the signature says so.
func RRF(a, b VectorSearchCandidates) VectorSearchCandidates {
	scores := make(map[string]float64, len(a.items)+len(b.items))
	for i, it := range a.items {
		scores[it.key] += 1.0 / float64(K+i+1)
	}
	for i, it := range b.items {
		scores[it.key] += 1.0 / float64(K+i+1)
	}

	// a first, so a shared key's vector is a's: b's Add is the one that meets
	// ErrDuplicateKey.
	merged := make([]candidate, 0, len(a.items)+len(b.items))
	merged = append(merged, a.items...)
	merged = append(merged, b.items...)
	sort.SliceStable(merged, func(i, j int) bool {
		si, sj := scores[merged[i].key], scores[merged[j].key]
		if si != sj {
			return si > sj
		}
		return merged[i].key < merged[j].key
	})

	var out VectorSearchCandidates
	for _, it := range merged {
		switch err := out.Add(it.key, scores[it.key], it.vector); {
		case err == nil:
		case errors.Is(err, ErrDuplicateKey):
			// The merge rule, applied: this is b's copy of a key a already
			// contributed, and a's entry — with the summed score — stands.
		case errors.Is(err, ErrDimensionMismatch):
			// Two inputs of different widths. Not reachable from one search; see
			// the doc comment. The entry is left out rather than made to fit,
			// because there is no width at which both halves are meaningful.
		}
	}
	return out
}
