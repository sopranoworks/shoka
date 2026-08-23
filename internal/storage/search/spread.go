package search

import "github.com/sopranoworks/shoka/internal/storage/document"

// How spread out the answer is: each row says how alike it is to the rows ABOVE
// it, and which one. The 2026-08-23 directive's measurement is what settled the
// shape, and it is per row rather than one figure, for a measured reason.
//
// # Why not one figure
//
// Every one-number reduction that was tried fails to separate the shapes it
// would exist to separate. Over three generated corpora — no near-duplicates,
// 15% and 40% near-duplicate fillers at stated similarities — the answers to
// one question family came back with a MEDIAN mean nearest-neighbour cosine of
// 0.833, 0.836 and 0.833, and an identical median max pair of 0.930: corpus
// redundancy does not project onto an answer aggregate, because what an answer
// holds follows the question, not the corpus census. And the absolute scale is
// the embedder's, not the caller's: with the deployment's embedder, twenty
// documents about twenty DIFFERENT things already sit at a ~0.75 pairwise
// background, so a lone "0.83" is unreadable without a baseline no one-shot
// caller has.
//
// What IS legible — without any calibration — is the contrast inside one
// answer: restatement pairs measured 0.93–1.00 against that same answer's
// ~0.75 background, and on the real corpus the pairs the values point at are
// exactly the restatements a reader recognises (a directive and its -complete
// report at 0.99; an rc4 update note and its rc5 twin at 0.996). Carrying the
// per-row values keeps that contrast; reducing them to one number is what
// throws it away.
//
// # What is measured, of what
//
// For each row after the first: the largest cosine between this row's chunk
// and the chunk of any row ABOVE it in the same answer, and the path of the
// row that cosine was measured against. The chunk compared is the one whose
// cosine the row already reports in `similarity` — each document's best part
// against the question — so "resembles" is a statement about the two passages
// a reader would actually be shown, not about whole files.
//
// Earlier rows only, deliberately. Reading top-down, the first appearance of a
// cluster is unmarked and every restatement of it points backward at a row the
// reader has already seen — which is the decision the caller faces (read on or
// skip), and is the same quantity MMR computes against its selected-so-far set
// and discards. A symmetric neighbourhood would mark both members of a pair
// and leave the reader to work out which one is the original.
//
// # The path reports; it does not judge
//
// No threshold makes a row "redundant", nothing is dropped, reordered or
// retried because of these values, and no consumer is advised. The answer
// carries a fact, as `truncated` does; the caller that composed the question
// is the one that decides whether its question was well put.

// Resemblance is one row's likeness to an earlier row of the same answer.
type Resemblance struct {
	// Path is the earlier row this row most resembles.
	Path string `json:"path"`
	// Similarity is the cosine between the two rows' best parts, on the same
	// scale as Match.Similarity.
	Similarity float64 `json:"similarity"`
}

// resemblance fills each row's Resembles from the answer's own rows.
//
// # It runs over the rows the answer OFFERS, and only those
//
// `held` is what C.arranged kept: the ordering applied, the limit applied, the
// exempt substring matches and the recency place included. That set — not the
// halves, not the fused pool, not the pre-cut population — is what the caller
// sees, so it is the only set these values may be measured over. MMR's own
// similarities, computed per half during selection, are measurements of a
// different population (each half's 2n pool, before the fusion, before the cut,
// before the walk's matches joined) and remain discarded.
//
// # What it costs
//
// At most k(k−1)/2 cosines for k rows, over vectors already in hand: a ranked
// candidate's chunk carries the vector it was selected by, and a row whose
// candidate carries none (a substring-only match) takes its file's best part
// from the same memoised read rows() already paid for. Measured on the
// deployment's embedder at limit 20 (190 cosines of 768 dimensions): ~50µs
// median per answer, 137µs worst observed; on the degraded route there are no
// vectors and the loop degenerates to ~1.5µs of skips. No file is opened and
// no network is touched.
//
// # A pair that cannot be measured contributes nothing
//
// Same rule as MMR's redundancy term: a pair either side of which carries no
// vector is a pair nothing measured, skipped rather than scored. A row no pair
// could be measured for keeps a nil Resembles — the first row of every answer,
// every row of a degraded answer, any row whose document has no stored vector —
// and nil means "not measured", which is not a resemblance of zero.
func (c C) resemblance(held []Candidate, rows []Match) {
	corpus := c.q.in.corpus
	if corpus == nil || len(held) != len(rows) {
		return
	}
	chunks := make([]document.Chunk, len(held))
	for i, cd := range held {
		at := cd.chunk
		if at.Vector() == nil {
			if best, ok := corpus.BestPart(c.q, cd.Key()); ok {
				at = best.At
			}
		}
		chunks[i] = at
	}
	for i := 1; i < len(rows); i++ {
		best, at := 0.0, -1
		for j := 0; j < i; j++ {
			sim, err := document.Cosine(chunks[i], chunks[j])
			if err != nil {
				continue
			}
			// Strict >, so a tie keeps the EARLIEST row that reached the value:
			// the result is reproducible from the rows alone.
			if at < 0 || sim > best {
				best, at = sim, j
			}
		}
		if at >= 0 {
			rows[i].Resembles = &Resemblance{Path: rows[at].Path, Similarity: best}
		}
	}
}
