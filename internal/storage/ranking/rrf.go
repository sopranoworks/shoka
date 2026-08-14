package ranking

import "sort"

// rrfK is reciprocal-rank fusion's damping constant, at its conventional 60.
//
// It is unexported because there is now exactly one fusion. It used to be exported so
// that storage's own fuseRRF could take its value from here rather than keep a second
// copy that could drift; fuseRRF is gone, its callers use the fusion below, and a
// constant exported for a caller that no longer exists is a claim about the package's
// surface that stopped being true. The value is unchanged.
const rrfK = 60

// rrfWeight is what one input contributes for a key it ranks at position i. It is the
// whole of the arithmetic, in one place, so the two fusions below cannot drift: the
// candidate fusion, which carries vectors, and FuseRanks, which carries nothing but an
// order.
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

// rrf is reciprocal-rank fusion, and it is on the base because it needs no vector.
//
//	score(d) = Σ over the inputs that rank d of  1 / (rrfK + rank(d) + 1)
//
// The two inputs are not on a comparable scale — a cosine lives in [0,1] and a BM25
// score is unbounded — which is the whole reason fusion is by RANK. Each input's own
// order is its ranking; nothing here re-sorts an input.
//
// # Why the base owns it
//
// It reads a key's POSITION and nothing else. The only vector it touches is the one it
// carries through unread, so nothing about it requires the guarantee
// VectorSearchCandidates provides — it sat on that type because the operations around
// it need the guarantee, not because this one does. Owning it here is what lets one
// implementation serve both the fused ranking and the no-embedding path, which used to
// have a second copy of this arithmetic (storage's fuseRRF) kept in step with this one
// by a test rather than by there being one of them.
//
// # It returns candidates rather than a set
//
// So that each leaf can wrap the result in ITS OWN type exactly once. A version
// returning Candidates would have every leaf rebuild the ranking a second time — a
// slice copy and a uniqueness map per search, for a set nothing looked at — and the
// leaves are where the fusion's two type-level questions are answered anyway: what the
// result may contain, and what it is called.
//
// # A key present in both inputs
//
// It gets one entry whose score is the sum of its two reciprocal ranks — that is what
// fusion means — and its VECTOR IS the receiver's. The rule is positional and not
// value-derived on purpose: a rule like "the higher-ranked input's" or "the longer
// one's" would make the fused set's contents depend on which half happened to measure
// a document better, and a later MMR over that set would then compute redundancy
// against a vector chosen by the ranking it is about to change.
//
// In Shoka's flow the choice is not observable: both halves take a path's vector from
// the same chunk index by the same argmax against the same query vector, so for a
// shared key the two vectors are the same vector. The rule exists so that stops being
// a coincidence the code relies on without saying.
//
// Order is fused score descending, then key ascending. The tie-break is by key and not
// by input position so that a.rrf(b) and b.rrf(a) agree wherever the scores do.
func (c Candidates) rrf(b Candidates) []Candidate {
	scores := make(map[string]float64, c.Len()+b.Len())
	for i, it := range c.items {
		scores[it.Key()] += rrfWeight(i)
	}
	for i, it := range b.items {
		scores[it.Key()] += rrfWeight(i)
	}

	// The receiver first, so a shared key's vector is the receiver's: b's copy is the
	// one skipped below.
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
		// The fused candidate is the admitted one with a new score. Its key and its
		// vector are carried over untouched, which is what keeps this a re-emission of
		// something an admission made rather than a second way to make one — see
		// fromAdmitted, and the anchor that enforces it.
		f := it
		f.relevance = scores[it.Key()]
		fused = append(fused, f)
	}
	return fused
}

// RRF fuses two rankings whose candidates carry usable vectors, and produces one.
//
// The fusion itself is the base's; what this adds is the one question that only exists
// where vectors do: the result must have a single width, because MMR will take cosines
// across it. An entry whose width disagrees with the fused set's is left out rather
// than made to fit, because there is no width at which both halves are meaningful.
//
// In practice it can leave nothing out. Each input is a VectorSearchCandidates and
// therefore already has one width, so the filter only fires when the two inputs
// disagree with each other — which in Shoka's flow would mean two halves embedded by
// different models.
//
// # Why this cannot return an error
//
// Both inputs are already sets, so every candidate here is already admitted and there
// is nothing left to reject. The two conditions that remain are DECIDED rather than
// discovered by a re-validation: a repeated key is the base's merge rule, applied, and
// a disagreeing width is an entry left out. Neither can leave the result invalid, so
// there is nothing for a caller to handle and the signature says so.
func (c VectorSearchCandidates) RRF(b VectorSearchCandidates) VectorSearchCandidates {
	fused := c.base.rrf(b.base)
	// Filtered IN PLACE, into the slice rrf just built. That slice is this call's own —
	// rrf makes it and returns it to exactly one caller, and fromAdmitted copies out of
	// it — so there is nothing else that could observe the rewrite, and a second buffer
	// here would be an allocation per search for a list that is read once. It shortens
	// or leaves alone: kept never overtakes the read cursor.
	kept := fused[:0]
	dims := 0
	for _, it := range fused {
		if dims != 0 && it.chunk.Vector().Width() != dims {
			continue
		}
		dims = it.chunk.Vector().Width()
		kept = append(kept, it)
	}
	return fromAdmitted(kept)
}

// FuseRanks fuses two ORDERINGS OF KEYS and returns the fused order.
//
// # Why this exists rather than a set
//
// Its caller — storage's OrderHybrid — has no candidates and never had any. It has a
// merged result set and two of its score columns, and what it needs is the order those
// two columns agree on. It used to express that by building two LexicalSearchCandidates
// out of bare paths, with a relevance written to keep the set self-consistent and
// documented as never read.
//
// That worked while a candidate was a key and a number. It stopped working when a
// candidate had to name WHICH PART of a document it refers to, because an ordering of
// paths names no part and cannot be made to: the honest options were to invent an
// ordinal — reintroducing exactly the meaningless zero Chunk exists to abolish — or to
// admit that this caller was never ranking candidates. This is the second.
//
// # What is shared with the candidate fusion, and what is not
//
// Shared: rrfK, rrfWeight and rrfBefore — the constant, the arithmetic and the order.
// Those are the three things that can silently disagree, and they are the three that
// storage's deleted fuseRRF did disagree on until a test was written to compare them.
//
// Not shared: the merge itself, because the elements are not the same thing. The
// candidate fusion has to decide WHICH copy of a key survives (the receiver's, so its
// vector is the one MMR later measures redundancy against) and re-emit a candidate with
// the fused score. Here there is only a key, so a key present in both inputs is one
// entry and there is nothing to choose.
//
// Order is fused score descending, then key ascending. A key in both inputs appears
// once, scored with the sum of its two reciprocal ranks.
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

// RRF fuses two lexical rankings and produces one.
//
// It is on this type for the same reason it is on the base: fusion reads positions,
// not vectors, so it is not the kind of operation LexicalSearchCandidates exists to
// keep out — see that type's doc, and R8, which enumerates this method by name rather
// than permitting a category.
//
// This is what the no-embedding path fuses with. Before there was a base to put the
// arithmetic on, that path used a second implementation over bare path lists
// (storage's fuseRRF), kept in step with the candidate fusion by a test that compared
// the two. There is one now, so there is nothing left to compare.
func (c LexicalSearchCandidates) RRF(b LexicalSearchCandidates) LexicalSearchCandidates {
	return fromAdmittedLexical(c.base.rrf(b.base))
}
