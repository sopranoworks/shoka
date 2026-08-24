package search

import (
	"math"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// How spread out the answer is: each row says how alike it is to the rows ABOVE
// it, and which one. Settled by measurement twice: the reason it was first
// chosen (three corpus shapes an aggregate could not separate) was RETRACTED —
// those shapes' redundancy was filler the questions never retrieved, and on
// corpora that pose the difference the aggregates separate the extremes — so
// the shape was decided again (2026-08-24 "settle what R carries"), on corpora
// whose redundancy reaches the retrieved rows, under two embedders. A third
// pass (2026-08-24 "measure the variance") tried the one figure the first two
// never did — a variance of the carried values — and the decision stood; its
// failure is in (2). These are the reasons that stand, and none of them is
// the retracted one:
//
// # Why per-row values and not a figure
//
// (1) Only the per-row form separates PARTIAL redundancy. On answers graded
// from "no restatements" through "the whole answer restates one document",
// every aggregate tried (mean pairwise, mean nearest-neighbour, max pair)
// reads a few restatements among many rows as noise — under BOTH embedders
// measured, the low grade read at or below the no-restatement baseline —
// while the per-row values rank the restatement rows above the same answer's
// background at every grade, and name the restated row. The extremes, which
// aggregates do separate, are the case a reader sees by looking at two rows;
// the graded middle is the case that needs an instrument.
//
// (2) An aggregate is unreadable without a number the caller does not have.
// Its scale is the embedder's — the same corpus's diverse answers read at
// different absolute levels under two embedders — so an absolute reading
// needs a calibration constant this package must not carry. And the
// SELF-calibrating aggregates (ratios and normalized forms computed from the
// answer's own pairs) fail structurally, measured: each normalizes by the
// answer's internal background, and at the redundant extreme — every row
// restating one document — no background remains, so they read like the
// fully diverse case or degenerate outright. The input they exist to expose
// is the input that destroys them. And a variance of the carried values — the
// spread itself, not a middle or a ratio of middles — fails its own way,
// measured: it is location-blind, so an answer whose rows all restate one
// document and an answer whose rows are merely uniformly unlike read the
// same, and the one case it does flag — a mixed answer — it flags under one
// embedder and inverts under the other. The per-row form keeps the material
// all of those forms consume, so the comparison stays the caller's.
//
// (3) What survives a change of embedder is exactly what this form carries.
// Absolute cosines move between embedders; the ordering of one answer's rows
// by these values, and the identity of the row pointed at, do not (measured:
// restatement rows rank above the answer's background and point into their
// own cluster under both embedders). The pointer is scale-free; the value is
// read by comparison against the same answer's other values, never against
// an absolute bar — which is why neither the code nor the contract states a
// threshold, a floor, or a typical value.
//
// (4) The caller's actions need rows, not a number: skip or merge the
// specific rows that restate one already seen; see which document a cluster
// collapses into. A figure supports only "re-ask or not", and a caller that
// wants a reduction can compute one from the carried values.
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
//
// Measured, not merely asserted (2026-08-24 "say whether the answer is
// lopsided"): every judgement computable from one answer's own values —
// gap splits, gap dominance, the metric's bound as an anchor, pointer
// concentration — was tried against the caller's re-ask decision and decides
// wrongly in both directions, differently under two embedders. A uniformly
// redundant answer has no internal contrast to judge by, a fully diverse one
// always offers a spurious largest gap, and "mostly one document" is a bar.
// Each fix is an external number, and the honest home for that number is the
// caller, who can calibrate it to their own deployment and purpose; these
// rows are the material for exactly that.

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
// from the same memoised read rows() already paid for. Measured at the
// answer's sizes the pass is microseconds; on the degraded route there are no
// vectors and the loop degenerates to skips. No file is opened and no network
// is touched.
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

// spreadOf is how spread out the answer's carried values are: the standard
// deviation of the values its rows carry in Resembles, over one answer.
//
// # Why the answer carries a figure beside the per-row values
//
// The seats bound what a search can hold, so an answer is the best of what was
// kept — and that can be the best of one neighbourhood. The rows alone do not
// show which: an answer whose rows all stand alike to the rows above them and
// an answer whose rows stand at different likenesses are both a list of paths
// and values, and a reader with twenty of each has no one fact that says the
// selection moved or stayed. The spread of the carried values is that fact,
// and it is the whole of what this reports. What the sameness or the movement
// MEANS — which neighbourhood, whether to ask differently — is the caller's
// question, per the section above: no bar, no verdict, and nothing here says
// what value is high.
//
// # Standard deviation, and only it
//
// Both forms were measured ("measure the variance"); the standard deviation is
// carried because it reads on the values' own scale — the same cosine scale
// `similarity` and `resembles.similarity` report — where the variance reads in
// that scale's square. One figure, not both: each is a monotone function of
// the other, so a second would be the same fact restated.
//
// # Over the carried values, and nothing wider
//
// The input is literally the rows' Resembles values: what resemblance()
// measured over the answer's own rows is what this summarizes, and nothing
// outside the answer — no pool, no half, no cut candidate — can reach it. The
// first row is not a zero: it carries nothing, and a phantom "perfectly
// unlike" observation would move both the middle and the spread of every
// answer. A row carrying nothing contributes nothing, and an answer whose
// rows carry nothing at all — one row, a degraded answer, no stored vectors —
// has no figure: absence, with the same meaning the per-row absence has (not
// measured, never zero).
func spreadOf(rows []Match) *float64 {
	n, sum := 0, 0.0
	for _, m := range rows {
		if m.Resembles != nil {
			n++
			sum += m.Resembles.Similarity
		}
	}
	if n == 0 {
		return nil
	}
	mean := sum / float64(n)
	dd := 0.0
	for _, m := range rows {
		if m.Resembles != nil {
			d := m.Resembles.Similarity - mean
			dd += d * d
		}
	}
	sd := math.Sqrt(dd / float64(n))
	return &sd
}
