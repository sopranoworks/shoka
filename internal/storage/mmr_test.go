package storage

import (
	"math"
	"sort"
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

// --- the half boundaries, and the identity at lambda = 1 ---------------------------

func fp(v float64) *float64 { return &v }

func pathsOf(ms []SearchMatch) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Path)
	}
	return out
}

// halfFixture is one fixed search, in the shape the flow actually produces it: each
// half's OWN retrieval output, plus the merged result set assembled from both.
//
// It is built so that all three things under test have something to bite on:
//   - the semantic half holds a near-duplicate pair, so MMR reorders it below lambda 1;
//   - the halves disagree, so RRF has work to do;
//   - notes/d.md is an exact match carrying a cosine BELOW the semantic floor. It was
//     scored on the cosine axis when the exact hits were scored, but the semantic
//     retrieval never returned it, so it is in NEITHER half's candidate list. It is the
//     entry the old merged-set boundary used to inject into the cosine ranking.
func halfFixture() (merged []SearchMatch, sem []VectorSearchResult, semVecs map[string][]float64, lexOrder []lexicalHit, chunkVecs map[string][]float64) {
	sem = []VectorSearchResult{
		{Path: "design/a.md", Similarity: 0.81},
		{Path: "design/a-copy.md", Similarity: 0.80},
		{Path: "reports/b.md", Similarity: 0.62},
	}
	semVecs = map[string][]float64{
		"design/a.md":      vec(1, 0, 0),
		"design/a-copy.md": vec(1, 0, 0), // an exact duplicate on the redundancy axis
		"reports/b.md":     vec(0, 1, 0),
	}
	lexOrder = []lexicalHit{
		{Path: "design/a.md", Score: 4.0},
		{Path: "reports/c.md", Score: 3.5},
		{Path: "reports/b.md", Score: 0.5},
	}
	chunkVecs = map[string][]float64{
		"design/a.md":      vec(1, 0, 0),
		"design/a-copy.md": vec(1, 0, 0),
		"reports/b.md":     vec(0, 1, 0),
		"reports/c.md":     vec(0, 0, 1),
		"notes/d.md":       vec(0, 1, 0),
	}
	merged = []SearchMatch{
		{Path: "design/a.md", Match: "both", Similarity: fp(0.81), Lexical: fp(4.0)},
		{Path: "design/a-copy.md", Match: "semantic", Similarity: fp(0.80)},
		{Path: "reports/b.md", Match: "semantic", Similarity: fp(0.62), Lexical: fp(0.5)},
		{Path: "reports/c.md", Match: "lexical", Lexical: fp(3.5)},
		{Path: "notes/d.md", Match: "exact", Similarity: fp(0.30)}, // below the floor
		{Path: "notes/e.md", Match: "exact"},                       // no score on either axis
	}
	return merged, sem, semVecs, lexOrder, chunkVecs
}

// fuseFixture runs the production seam over the fixture at the given parameters.
func fuseFixture(p MMRParams) []string {
	merged, sem, semVecs, lexOrder, chunkVecs := halfFixture()
	semPicks, _ := mmrSelect(semanticHalfCandidates(sem, semVecs), p)
	lexPicks, _ := mmrSelect(lexicalHalfCandidates(lexOrder, chunkVecs), p)
	return pathsOf(fuseHalfRankings(merged, mmrKeys(semPicks), mmrKeys(lexPicks)))
}

// TestMMR_LambdaOneIsTheIdentityOnTheFusedOrdering: at the shipped defaults the fused
// ordering is the one the halves' raw retrieval orders produce — MMR permutes nothing.
// Asserted on a fixed input, not argued.
func TestMMR_LambdaOneIsTheIdentityOnTheFusedOrdering(t *testing.T) {
	merged, sem, _, lexOrder, _ := halfFixture()

	// The halves' own retrieval orders, with no MMR between them and the fusion.
	rawSem := make([]string, 0, len(sem))
	for _, r := range sem {
		rawSem = append(rawSem, r.Path)
	}
	rawLex := make([]string, 0, len(lexOrder))
	for _, h := range lexOrder {
		rawLex = append(rawLex, h.Path)
	}
	want := pathsOf(fuseHalfRankings(merged, rawSem, rawLex))

	eqStrings(t, "default MMR vs no MMR at all", fuseFixture(defaultMMRParams()), want)

	// Not vacuous: a lambda that engages the redundancy term moves the near-duplicate
	// out of the semantic half's second seat, and the fused ordering follows.
	moved := fuseFixture(MMRParams{Lambda: 0.5})
	same := true
	for i := range moved {
		if moved[i] != want[i] {
			same = false
			break
		}
	}
	if same {
		t.Fatalf("lambda 0.5 produced the same order as lambda 1 (%v); the fixture does not exercise MMR", moved)
	}

	// And the no-lexical-signal branch is still byte-identical to OrderHybrid's.
	simOnly := []SearchMatch{
		{Path: "a.md", Similarity: fp(0.9)},
		{Path: "b.md", Similarity: fp(0.7)},
		{Path: "c.md", Similarity: fp(0.7)}, // a tie, to pin the tie-break too
		{Path: "d.md"},                      // no score on either axis
	}
	eqStrings(t, "similarity-only branch",
		pathsOf(fuseHalfRankings(simOnly, []string{"a.md", "b.md", "c.md"}, nil)),
		pathsOf(OrderHybrid(simOnly)))
}

// TestHalfBoundary_ExactMatchOutsideBothHalvesSurvives: notes/d.md is in neither half's
// candidate list, so nothing ranks it and it fuses to 0. It must still be in the fused
// result, and it must still survive the trim — the concern recorded in the
// 2026-08-12 half-boundary progress note.
func TestHalfBoundary_ExactMatchOutsideBothHalvesSurvives(t *testing.T) {
	merged, sem, semVecs, lexOrder, chunkVecs := halfFixture()
	semPicks, _ := mmrSelect(semanticHalfCandidates(sem, semVecs), defaultMMRParams())
	lexPicks, _ := mmrSelect(lexicalHalfCandidates(lexOrder, chunkVecs), defaultMMRParams())
	fused := fuseHalfRankings(merged, mmrKeys(semPicks), mmrKeys(lexPicks))

	if len(fused) != len(merged) {
		t.Fatalf("fusion returned %d of %d entries: %v", len(fused), len(merged), pathsOf(fused))
	}
	found := false
	for _, m := range fused {
		if m.Path == "notes/d.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the below-floor exact match vanished from the fused result: %v", pathsOf(fused))
	}
	// And through the trim, at a limit tight enough that the addition cap binds.
	trimmed := pathsOf(trimAdditions(fused, 1))
	found = false
	for _, p := range trimmed {
		if p == "notes/d.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the below-floor exact match was trimmed away: %v", trimmed)
	}
}

// TestHalfBoundary_OnlyExactMatchesMove pins what changed when the halves stopped being
// built from the merged set.
//
// The merged set carries cosines the semantic retrieval never returned — an exact match
// below the floor, here y.md at 0.44 — and the old boundary gave those a rank on the
// cosine axis. The new boundary does not, so such an entry fuses to 0 and sorts after
// everything ranked. Nothing else moves: every entry a half DID retrieve keeps its rank,
// because the entries that lost their rank all sat below it.
//
// That is an ordering change and it is reported as one. It is not a result-set change:
// only exact matches can lose a rank this way, and the trim keeps every exact match.
func TestHalfBoundary_OnlyExactMatchesMove(t *testing.T) {
	sem := []VectorSearchResult{{Path: "x.md", Similarity: 0.50}}
	semVecs := map[string][]float64{"x.md": vec(1, 0)}
	lexOrder := []lexicalHit{{Path: "p.md", Score: 3.0}, {Path: "q.md", Score: 2.0}, {Path: "z.md", Score: 1.0}}
	chunkVecs := map[string][]float64{
		"x.md": vec(1, 0), "p.md": vec(0, 1), "q.md": vec(1, 1), "z.md": vec(0, 1), "y.md": vec(1, 0),
	}
	merged := []SearchMatch{
		{Path: "p.md", Match: "lexical", Lexical: fp(3.0)},
		{Path: "x.md", Match: "semantic", Similarity: fp(0.50)},
		{Path: "q.md", Match: "lexical", Lexical: fp(2.0)},
		{Path: "z.md", Match: "lexical", Lexical: fp(1.0)},
		{Path: "y.md", Match: "exact", Similarity: fp(0.44)}, // below the floor, in neither half
	}
	semPicks, _ := mmrSelect(semanticHalfCandidates(sem, semVecs), defaultMMRParams())
	lexPicks, _ := mmrSelect(lexicalHalfCandidates(lexOrder, chunkVecs), defaultMMRParams())

	byHalves := pathsOf(fuseHalfRankings(merged, mmrKeys(semPicks), mmrKeys(lexPicks)))
	byMergedSet := pathsOf(OrderHybrid(merged))

	eqStrings(t, "merged-set boundary", byMergedSet, []string{"p.md", "x.md", "q.md", "y.md", "z.md"})
	eqStrings(t, "retrieval-output boundary", byHalves, []string{"p.md", "x.md", "q.md", "z.md", "y.md"})

	// Only y.md moved, and only downward.
	for _, p := range []string{"p.md", "x.md", "q.md"} {
		if indexOf(byHalves, p) != indexOf(byMergedSet, p) {
			t.Fatalf("%s moved; only exact matches outside both halves should move", p)
		}
	}
	if indexOf(byHalves, "y.md") <= indexOf(byMergedSet, "y.md") {
		t.Fatalf("y.md did not move down: %v vs %v", byHalves, byMergedSet)
	}

	// The result SET is the same through the trim, at a limit where the cap binds.
	eqStrings(t, "trimmed set",
		sorted(pathsOf(trimAdditions(fuseHalfRankings(merged, mmrKeys(semPicks), mmrKeys(lexPicks)), 2))),
		sorted(pathsOf(trimAdditions(OrderHybrid(merged), 2))))
}

func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}

func sorted(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)
	return out
}

// TestMMR_HalvesAreScoredSeparately: the lexical half's relevance is BM25 and the
// semantic half's is cosine, and neither is ever compared with the other. If the halves
// were pooled, the unbounded scale would swamp the bounded one. Each half's top pick
// must come from its own retrieval output.
func TestMMR_HalvesAreScoredSeparately(t *testing.T) {
	sem := []VectorSearchResult{{Path: "cos-top.md", Similarity: 0.90}, {Path: "lex-top.md", Similarity: 0.10}}
	semVecs := map[string][]float64{"cos-top.md": vec(0, 1), "lex-top.md": vec(1, 0)}
	lexOrder := []lexicalHit{{Path: "lex-top.md", Score: 9.0}, {Path: "cos-top.md", Score: 0.1}}

	semPick, _ := mmrSelect(semanticHalfCandidates(sem, semVecs), MMRParams{N: 1, Lambda: 0.5})
	lexPick, _ := mmrSelect(lexicalHalfCandidates(lexOrder, semVecs), MMRParams{N: 1, Lambda: 0.5})
	eqStrings(t, "semantic half", keys(semPick), []string{"cos-top.md"})
	eqStrings(t, "lexical half", keys(lexPick), []string{"lex-top.md"})
}

// TestMMR_UnselectedAreNotDroppedFromASearchResult: N < M removes a candidate from a
// HALF's ranking, which is the mechanism. It must not remove the document from the
// result set.
func TestMMR_UnselectedAreNotDroppedFromASearchResult(t *testing.T) {
	merged, sem, semVecs, lexOrder, chunkVecs := halfFixture()
	semPicks, _ := mmrSelect(semanticHalfCandidates(sem, semVecs), MMRParams{N: 1, Lambda: 0.5})
	lexPicks, _ := mmrSelect(lexicalHalfCandidates(lexOrder, chunkVecs), MMRParams{N: 1, Lambda: 0.5})
	out := fuseHalfRankings(merged, mmrKeys(semPicks), mmrKeys(lexPicks))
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
