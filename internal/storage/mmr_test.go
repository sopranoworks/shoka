package storage

import (
	"math"
	"testing"
)

// The vectors in this file are hand-built and low-dimensional so every expected
// ordering can be derived by hand from the formula in mmr.go rather than read off a
// run. Nothing here embeds anything or calls a backend.

func vec(xs ...float64) []float64 { return xs }

func keys(cs []mmrCandidate) []string { return mmrKeys(cs) }

func eqStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
	}
}

// TestMMR_FirstPickIsTopRankedAtEveryLambda: the selected set is empty on the first
// round, so the redundancy term has nothing to measure and the penalty is zero for
// everyone. The top-ranked candidate is therefore picked first unconditionally —
// including at lambda 0, where relevance is otherwise ignored entirely.
func TestMMR_FirstPickIsTopRankedAtEveryLambda(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "top", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "b", Relevance: 0.9, Vector: vec(0, 1)},
		{Key: "c", Relevance: 0.5, Vector: vec(0.6, 0.8)},
	}
	for _, lambda := range []float64{0, 0.25, 0.5, 0.75, 1} {
		picks, _ := mmrSelect(cands, MMRParams{Lambda: lambda})
		if len(picks) == 0 || picks[0].Key != "top" {
			t.Fatalf("lambda %v: first pick %v, want \"top\"", lambda, keys(picks))
		}
	}
}

// TestMMR_LambdaOneIsTheRelevanceOrder: lambda 1 collapses the score to Sim(D,Q), so
// the selection is the half's own ranking, unchanged. This is the property the
// shipped default rests on.
func TestMMR_LambdaOneIsTheRelevanceOrder(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "b", Relevance: 0.9, Vector: vec(1, 0)}, // an exact duplicate of a
		{Key: "c", Relevance: 0.8, Vector: vec(0, 1)},
	}
	picks, rest := mmrSelect(cands, defaultMMRParams())
	eqStrings(t, "picks", keys(picks), []string{"a", "b", "c"})
	if len(rest) != 0 {
		t.Fatalf("rest: got %v, want none", keys(rest))
	}
}

// TestMMR_LoserOfOneRoundWinsALater: a candidate that loses a round is NOT discarded.
// It is re-scored against the larger selected set next round, and because every other
// candidate is re-scored too, it can win one it previously lost.
//
// By hand at lambda 0.5, first pick "a" (1,0):
//
//	round 2, selected {a}: f = .5*.9 - .5*0      = .450   <- wins
//	                       g = .5*.8 - .5*0      = .400
//	                       e = .5*.6 - .5*.7071  = -.054  <- loses to g
//	round 3, selected {a,f}: g = .5*.8 - .5*1     = -.100
//	                         e = .5*.6 - .5*.7071 = -.054  <- now beats g
func TestMMR_LoserOfOneRoundWinsALater(t *testing.T) {
	h := math.Sqrt2 / 2
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "f", Relevance: 0.9, Vector: vec(0, 1)},
		{Key: "g", Relevance: 0.8, Vector: vec(0, 1)}, // duplicate of f
		{Key: "e", Relevance: 0.6, Vector: vec(h, h)},
	}
	picks, _ := mmrSelect(cands, MMRParams{Lambda: 0.5})
	eqStrings(t, "picks", keys(picks), []string{"a", "f", "e", "g"})
}

// TestMMR_ExactDuplicateIsPenalisedMaximally: an exact duplicate of an already
// selected candidate carries the largest penalty the term can produce (cosine 1), so
// at lambda 0.5 it falls behind a candidate with lower relevance that duplicates
// nothing.
func TestMMR_ExactDuplicateIsPenalisedMaximally(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "dup", Relevance: 0.95, Vector: vec(1, 0)},
		{Key: "other", Relevance: 0.30, Vector: vec(0, 1)},
	}
	picks, _ := mmrSelect(cands, MMRParams{Lambda: 0.5})
	eqStrings(t, "picks", keys(picks), []string{"a", "other", "dup"})
}

// TestMMR_PenaltyIsMaxNotMean: a candidate similar to ONE selected item is penalised
// for that one item even when it is dissimilar to every other selected item.
//
// "p" duplicates "c" and is orthogonal to "a" and "b": max penalty 1, mean penalty
// 1/3. At lambda 0.5 the max puts "q" (relevance 0.70, cosine 0.5774 to all three)
// ahead of "p" (relevance 0.75) — .0613 against -.125. Under a mean it would be
// .208 against .0613 and "p" would come first, which is the ordering this test
// exists to exclude.
func TestMMR_PenaltyIsMaxNotMean(t *testing.T) {
	third := 1 / math.Sqrt(3)
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.00, Vector: vec(1, 0, 0)},
		{Key: "b", Relevance: 0.90, Vector: vec(0, 1, 0)},
		{Key: "c", Relevance: 0.80, Vector: vec(0, 0, 1)},
		{Key: "p", Relevance: 0.75, Vector: vec(0, 0, 1)},
		{Key: "q", Relevance: 0.70, Vector: vec(third, third, third)},
	}
	picks, _ := mmrSelect(cands, MMRParams{Lambda: 0.5})
	eqStrings(t, "picks", keys(picks), []string{"a", "b", "c", "q", "p"})
}

// TestMMR_SelectionStopsAtN: selection stops the moment N is reached and the
// remaining M - N are simply not selected. They are reported, in the half's own
// order, so a caller for whom the ranking is the result order can keep them.
func TestMMR_SelectionStopsAtN(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "b", Relevance: 0.9, Vector: vec(0, 1)},
		{Key: "c", Relevance: 0.8, Vector: vec(1, 0)},
		{Key: "d", Relevance: 0.7, Vector: vec(0, 1)},
		{Key: "e", Relevance: 0.6, Vector: vec(1, 1)},
	}
	picks, rest := mmrSelect(cands, MMRParams{N: 2, Lambda: 0.5})
	eqStrings(t, "picks", keys(picks), []string{"a", "b"})
	eqStrings(t, "rest", keys(rest), []string{"c", "d", "e"})
}

// TestMMR_MCapsTheCandidateList: M bounds what MMR is given at all. Candidates beyond
// M are never scored — they are not in the list — which is exactly why narrowing a
// half before MMR runs removes the documents MMR exists to reach.
func TestMMR_MCapsTheCandidateList(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "dup", Relevance: 0.9, Vector: vec(1, 0)},
		{Key: "distinct", Relevance: 0.8, Vector: vec(0, 1)},
	}
	// With the whole list, MMR promotes the distinct document over the duplicate.
	picks, _ := mmrSelect(cands, MMRParams{N: 2, Lambda: 0.5})
	eqStrings(t, "wide", keys(picks), []string{"a", "distinct"})
	// Narrowed to two, the duplicate group fills M and there is nothing to promote:
	// the same N as before MMR existed.
	picks, rest := mmrSelect(cands, MMRParams{M: 2, N: 2, Lambda: 0.5})
	eqStrings(t, "narrow", keys(picks), []string{"a", "dup"})
	eqStrings(t, "narrow rest", keys(rest), []string{"distinct"})
}

// TestMMR_LambdaZeroIgnoresRelevanceAfterTheFirstPick: at lambda 0 the score is
// -max Sim(D,Dj) alone, so after the unconditional first pick a far less relevant
// candidate wins purely by being unlike what is already selected.
func TestMMR_LambdaZeroIgnoresRelevanceAfterTheFirstPick(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.00, Vector: vec(1, 0)},
		{Key: "near", Relevance: 0.90, Vector: vec(0.99, 0.14)},
		{Key: "far", Relevance: 0.05, Vector: vec(0, 1)},
	}
	picks, _ := mmrSelect(cands, MMRParams{Lambda: 0})
	eqStrings(t, "picks", keys(picks), []string{"a", "far", "near"})
}

// TestMMR_CandidateWithoutAVectorIsNotDropped: the lexical half has candidates with
// no stored chunk whenever the vector index is absent, still building, or has not
// reached the file. Their redundancy cannot be computed, so the penalty is zero —
// they are ranked on relevance and they are still selected.
func TestMMR_CandidateWithoutAVectorIsNotDropped(t *testing.T) {
	cands := []mmrCandidate{
		{Key: "a", Relevance: 1.0, Vector: vec(1, 0)},
		{Key: "dup", Relevance: 0.9, Vector: vec(1, 0)},
		{Key: "novec", Relevance: 0.5}, // no vector at all
	}
	picks, rest := mmrSelect(cands, MMRParams{Lambda: 0.5})
	// "novec" carries no penalty, so at .25 it beats the duplicate's .95*.5-.5 = -.025.
	eqStrings(t, "picks", keys(picks), []string{"a", "novec", "dup"})
	if len(rest) != 0 {
		t.Fatalf("rest: got %v, want none", keys(rest))
	}
	// And with no vectors anywhere, MMR is the relevance order at every lambda.
	none := []mmrCandidate{
		{Key: "x", Relevance: 3},
		{Key: "y", Relevance: 2},
		{Key: "z", Relevance: 1},
	}
	for _, lambda := range []float64{0, 0.5, 1} {
		picks, _ := mmrSelect(none, MMRParams{Lambda: lambda})
		eqStrings(t, "no vectors", keys(picks), []string{"x", "y", "z"})
	}
}

// --- the behaviour-preserving assertion -------------------------------------------

func fp(v float64) *float64 { return &v }

// mmrFixture is one fixed merged result set with a vector per path, built so that
// the two halves disagree (so RRF has something to do) and so that two documents are
// near-duplicates of each other (so MMR has something to do).
func mmrFixture() ([]SearchMatch, map[string][]float64) {
	merged := []SearchMatch{
		{Path: "design/a.md", Match: "exact", Similarity: fp(0.81), Lexical: fp(4.0)},
		{Path: "design/a-copy.md", Match: "semantic", Similarity: fp(0.80), Lexical: fp(3.9)},
		{Path: "reports/b.md", Match: "semantic", Similarity: fp(0.62), Lexical: fp(0.5)},
		{Path: "reports/c.md", Match: "lexical", Lexical: fp(3.5)},
		{Path: "notes/d.md", Match: "exact", Similarity: fp(0.55)},
		{Path: "notes/e.md", Match: "exact"}, // no score on either axis
	}
	vecs := map[string][]float64{
		"design/a.md":      vec(1, 0, 0),
		"design/a-copy.md": vec(1, 0, 0), // an exact duplicate on the redundancy axis
		"reports/b.md":     vec(0, 1, 0),
		"reports/c.md":     vec(0, 0, 1),
		"notes/d.md":       vec(0, 1, 0),
	}
	return merged, vecs
}

func pathsOf(ms []SearchMatch) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Path)
	}
	return out
}

// TestMMR_LambdaOneReproducesTodaysOrdering is the behaviour-preserving assertion the
// directive requires: at the shipped defaults the ordering out of each half — and so
// the fused ordering — is identical to the ordering that predates MMR, on a fixed
// input. Asserted, not argued.
func TestMMR_LambdaOneReproducesTodaysOrdering(t *testing.T) {
	merged, vecs := mmrFixture()
	before := pathsOf(OrderHybrid(merged))
	after := pathsOf(orderHybridMMR(merged, vecs, defaultMMRParams()))
	eqStrings(t, "default MMR vs pre-MMR ordering", after, before)

	// The same assertion on the no-lexical-signal branch, which is a separate path.
	simOnly := []SearchMatch{
		{Path: "a.md", Similarity: fp(0.9)},
		{Path: "b.md", Similarity: fp(0.7)},
		{Path: "c.md", Similarity: fp(0.7)}, // a tie, to pin the tie-break too
		{Path: "d.md"},
	}
	eqStrings(t, "similarity-only branch",
		pathsOf(orderHybridMMR(simOnly, vecs, defaultMMRParams())),
		pathsOf(OrderHybrid(simOnly)))

	// And the assertion is not vacuous: a lambda that engages the redundancy term
	// moves the near-duplicate, on this same input.
	moved := pathsOf(orderHybridMMR(merged, vecs, MMRParams{Lambda: 0.5}))
	same := true
	for i := range moved {
		if moved[i] != before[i] {
			same = false
			break
		}
	}
	if same {
		t.Fatalf("lambda 0.5 produced the same order as lambda 1 (%v); the fixture does not exercise MMR", moved)
	}
}

// TestMMR_HalvesAreScoredSeparately: the lexical half's relevance is BM25 and the
// semantic half's is cosine, and neither is ever compared with the other. A BM25
// score of 4.0 and a cosine of 0.81 belong to the same document here; if the halves
// were pooled, the unbounded scale would swamp the bounded one. Selecting one pick
// per half must therefore give each half's own top document.
func TestMMR_HalvesAreScoredSeparately(t *testing.T) {
	merged := []SearchMatch{
		{Path: "lex-top.md", Lexical: fp(9.0), Similarity: fp(0.10)},
		{Path: "cos-top.md", Lexical: fp(0.1), Similarity: fp(0.90)},
	}
	vecs := map[string][]float64{"lex-top.md": vec(1, 0), "cos-top.md": vec(0, 1)}
	sem, _ := mmrSelect(halfCandidates(merged, similarityOf, vecs), MMRParams{N: 1, Lambda: 0.5})
	lex, _ := mmrSelect(halfCandidates(merged, lexicalOf, vecs), MMRParams{N: 1, Lambda: 0.5})
	eqStrings(t, "semantic half", keys(sem), []string{"cos-top.md"})
	eqStrings(t, "lexical half", keys(lex), []string{"lex-top.md"})
}

// TestMMR_UnselectedAreNotDroppedFromASearchResult: N < M removes a candidate from a
// HALF's ranking, which is the mechanism. It must not remove the document from the
// result set — a document ranked by neither half still appears, after the ranked ones.
func TestMMR_UnselectedAreNotDroppedFromASearchResult(t *testing.T) {
	merged, vecs := mmrFixture()
	out := orderHybridMMR(merged, vecs, MMRParams{N: 1, Lambda: 0.5})
	if len(out) != len(merged) {
		t.Fatalf("got %d results, want all %d: %v", len(out), len(merged), pathsOf(out))
	}
	seen := map[string]bool{}
	for _, p := range pathsOf(out) {
		seen[p] = true
	}
	for _, m := range merged {
		if !seen[m.Path] {
			t.Fatalf("%s disappeared from the result set", m.Path)
		}
	}
}
