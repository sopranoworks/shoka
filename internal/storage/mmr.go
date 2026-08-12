package storage

// Maximal Marginal Relevance, run INSIDE each retrieval half, before fusion.
//
// # Why inside each half rather than once on the merged list
//
// Reciprocal-rank fusion reconciles two RANKINGS. If a half's ranking carries three
// documents that say the same thing, RRF is reconciling that redundancy rather than
// resolving it: the group is ranked three times, on both axes, and the positions the
// group occupies are positions no other material can reach. Removing the redundancy
// before the fusion means each half hands RRF a ranking of DISTINCT material, which
// is what RRF is able to combine. Running MMR once on the merged list instead would
// have to compare a cosine against a BM25 score to decide relevance, and those are
// not on a comparable scale — which is the reason RRF exists here at all.
//
// So: the semantic half's relevance is cosine and the lexical half's relevance is
// BM25, each used only within its own half. No score from one half is ever compared
// with a score from the other.
//
// # The mechanism
//
//	MMR(Dᵢ) = λ · Sim(Dᵢ, Q) − (1 − λ) · max Sim(Dᵢ, Dⱼ)     for Dⱼ ∈ selected
//
// This is a SCORE, not a filter. Nothing is discarded for being similar to something
// else and no similarity threshold is applied. Selection is greedy and one pick at a
// time: after each pick every still-unselected candidate is re-scored against the
// larger selected set, so a candidate that loses one round can win a later one. Its
// score is not fixed in advance.
//
// `max`, not mean: one near-duplicate already selected is enough to make a candidate
// redundant, and a mean over the selected set would dilute that away as the set grew.
//
// Cost is N × M similarity computations at worst, not M²/2, because selection stops
// at N. They are dot products over vectors already in the chunk index — no embedding
// call and no inference.

// MMRParams are the three parameters of §2 of the 2026-08-12 directive.
//
// # The defaults preserve today's behaviour and are derived from no measurement
//
// M and N default to "every candidate the half produced", and λ defaults to 1.0,
// which collapses the score to Sim(Dᵢ, Q) — the half's own relevance ranking, i.e.
// exactly the ordering that was fused before this mechanism existed. That is the
// whole basis for the defaults: they are the identity, chosen so that introducing
// the stage changes the shape of the flow and nothing else. No sweep was run, no
// corpus was built, and no value here is claimed to retrieve better than another.
//
// Widening a half — raising M — is a separate change: it needs a benchmark that has
// not been run, and every retrieval constant keeps the value it had.
type MMRParams struct {
	// M caps the candidate list MMR is given. 0 means no cap: MMR sees whatever the
	// half retrieved, which today is bounded upstream by hybridCandidatePool for the
	// half's additions.
	//
	// M is not a cosmetic bound. When a corpus holds many documents saying the same
	// thing, they crowd the top of a relevance ranking, and MMR's purpose is to spend
	// the slots they would have taken on whatever else is in M. If M is narrow enough
	// to be filled by the duplicate group alone, there is nothing else to promote and
	// the result is the same N as before — narrowing a half before MMR runs does not
	// merely reduce MMR's room, it removes the documents MMR exists to reach.
	M int
	// N is how many picks to make. Selection stops the moment N is reached; the
	// remaining M − N are simply not selected. 0 means every candidate, at which
	// point MMR only permutes the list.
	N int
	// Lambda weighs relevance against the redundancy penalty. 1.0 is Sim(Dᵢ, Q)
	// alone; 0.0 drops relevance entirely after the first pick, which is why both
	// endpoints are degenerate and the useful range is between them.
	Lambda float64
}

const (
	// mmrDefaultM / mmrDefaultN: no cap, and select every candidate.
	mmrDefaultM = 0
	mmrDefaultN = 0
	// mmrDefaultLambda = 1.0 reproduces the pre-MMR ordering exactly. See MMRParams.
	mmrDefaultLambda = 1.0
)

// defaultMMRParams is the shipped configuration: the identity described above.
func defaultMMRParams() MMRParams {
	return MMRParams{M: mmrDefaultM, N: mmrDefaultN, Lambda: mmrDefaultLambda}
}

// mmrCandidate is one candidate inside one half.
//
// Relevance is on the HALF's own scale — cosine for the semantic half, BM25 for the
// lexical half — and is never compared across halves.
//
// Vector is the vector of the chunk the search selected for this candidate, which is
// what redundancy is measured between: not a whole-document vector, and never a
// re-embedding.
type mmrCandidate struct {
	Key       string
	Relevance float64
	Vector    []float64
}

// mmrSelect runs the greedy selection over ONE half's ranking.
//
// `ranked` must already be in the half's own relevance order, best first. Requiring
// that rather than sorting here is what makes the tie-break the half's own: the
// caller decides how equal scores are ordered, and MMR preserves that decision both
// for the first pick and for every later tie.
//
// It returns the picks in selection order and everything it did not select, the
// latter in the half's own order. A caller fusing rankings uses the picks alone —
// that is the mechanism, the unselected are absent from this half's ranking. A
// caller for whom this ranking IS the result order must append the remainder, since
// not being selected is not grounds for a document to disappear from a search.
func mmrSelect(ranked []mmrCandidate, p MMRParams) (selected, unselected []mmrCandidate) {
	cands := ranked
	var beyondM []mmrCandidate
	if p.M > 0 && len(cands) > p.M {
		beyondM = cands[p.M:]
		cands = cands[:p.M]
	}
	n := p.N
	if n <= 0 || n > len(cands) {
		n = len(cands)
	}

	taken := make([]bool, len(cands))
	selected = make([]mmrCandidate, 0, n)
	for len(selected) < n {
		best := -1
		var bestScore float64
		for i := range cands {
			if taken[i] {
				continue
			}
			if len(selected) == 0 {
				// The selected set is empty, so the redundancy term has nothing to
				// measure against and every candidate's penalty is zero. cands is the
				// half's own ranking, so the first unselected entry IS the top-ranked
				// candidate: it is picked first unconditionally, at every λ including 0.
				best = i
				break
			}
			score := p.Lambda*cands[i].Relevance - (1-p.Lambda)*maxSelectedSimilarity(cands[i], selected)
			// Strict >, so a tie keeps the candidate that ranked higher in the half's
			// own order. Selection is then reproducible from the input alone.
			if best < 0 || score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			break
		}
		taken[best] = true
		selected = append(selected, cands[best])
	}

	unselected = make([]mmrCandidate, 0, len(cands)-len(selected)+len(beyondM))
	for i := range cands {
		if !taken[i] {
			unselected = append(unselected, cands[i])
		}
	}
	unselected = append(unselected, beyondM...)
	return selected, unselected
}

// maxSelectedSimilarity is the redundancy term: the LARGEST similarity between this
// candidate and anything already selected.
//
// It does not ask whether a vector is present, and it must not be made to. A cosine is
// between two vectors; V · null is not zero, it is not an operation, and a branch that
// returns a number for it invents a result for a computation that never happened —
// while making a missing operand indistinguishable from a real measurement, since 0 is
// a cosine and means orthogonal.
//
// Nor is there anything to ask about. Every candidate holds a chunk vector, because
// holding one is what made it a candidate: a zero vector has no norm, so cosine is
// undefined for it and it cannot be scored, ranked or thresholded, and a file with no
// vector is not a candidate at all. An index in which that is untrue is corrupt, and a
// corrupt index is detected elsewhere and never reaches the ranking path.
//
// The selected set is never empty here — mmrSelect takes the first pick without
// consulting this function — so the loop always runs at least once and `best` is
// always a computed cosine.
func maxSelectedSimilarity(c mmrCandidate, selected []mmrCandidate) float64 {
	best := 0.0
	for i, s := range selected {
		sim := cosineSimilarity(c.Vector, s.Vector)
		if i == 0 || sim > best {
			best = sim
		}
	}
	return best
}

// mmrKeys is a selection as a ranking of keys, which is the form fuseRRF consumes.
func mmrKeys(cands []mmrCandidate) []string {
	out := make([]string, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.Key)
	}
	return out
}
