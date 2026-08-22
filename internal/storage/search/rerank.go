package search

import (
	"context"
	"fmt"
	"sort"
)

const (
	// rerankCandidates bounds how many of the set's candidates are offered to the
	// judge. Recall@30 was 13/13 on the 2026-08-04 measurement corpus, so a
	// 30-candidate set contains the answering document for every phrasing measured
	// and the judge always has it to find. Same value, same reason, as
	// pkg/librarian's rerankCandidates.
	rerankCandidates = 30
	// rerankPicks is how many the judge's verdict is allowed to promote. Five is
	// what was measured; it comfortably covers the three slots a search reads
	// automatically. Same value, same reason, as pkg/librarian's rerankPicks.
	rerankPicks = 5
)

// Judge scores passages against a query, one score per passage in passage order,
// higher being more relevant.
//
// It is the same shape as librarian.CrossEncoder, and librarian.CrossEncoder
// satisfies it — deliberately, because this package must not import the librarian
// and cannot: internal/storage is in the root module and pkg/ is a separate module
// whose Anchor 4 invariant (internal/archlint/pkg_module_boundary_test.go) forbids
// the reverse edge. An interface named where it is USED is the seam that lets one
// implementation serve both without either package depending on the other.
type Judge interface {
	Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// RerankOutcome is what happened, for a trace. A degrade is NOT an error the query
// sees — the retrieval order is a perfectly good answer and is what the caller had
// a moment ago — so unless it is counted here it is invisible entirely, and a
// configured judge that silently stopped answering looks exactly like one that was
// never configured.
type RerankOutcome struct {
	// Calls is attempts made: 1 when the judge was asked, 0 when there was nothing
	// to ask about.
	Calls int
	// Degraded is how many of those fell back to the caller's order.
	Degraded int
	// Err is why, kept for the trace. It is never returned to the query, and it is
	// the caller's to log; ErrJudgeNotReproducible arrives here intact through
	// errors.Is, which is the point of it being a distinct error.
	Err error
}

// rerank asks the judge to reorder the set, and returns the caller's order
// unchanged if it will not.
//
// # It is unexported, and that is deliberate
//
// Re-ranking is a stage of the derivation, so it happens inside it (ToCvec) and
// nowhere else. An exported reranker would be one more thing a caller could do to a C
// after the question had finished selecting it — which is the shape this package was
// reorganised to remove — and there is no consumer that wants one.
//
// # Where the passages come from
//
// From the candidates. Each one carries the words at the position it names — taken by
// the retrieval that found it, from the document it had open — so the judge is shown
// the passage the candidate IS, and nothing is read, resolved or asked for here.
//
// It used to be a function the caller supplied, which in practice reached into the
// result set the caller was assembling on the side: the judge was shown the ANSWER's
// excerpt for a file rather than the excerpt of the part the candidate names. Then it
// was a method on the corpus, which re-opened the document to answer a question the
// candidate had already been read for.
//
// # The gate this preserves
//
// The judge's own contract is unchanged and lives where it always did, in
// pkg/librarian/crossencoder.go: ONE (query, passage) pair per request, the whole
// ranking held under a process-wide gate, and a verification re-read afterwards that
// fails the call with ErrJudgeNotReproducible when the endpoint does not reproduce its
// own score. This method is the other half of that gate — the half that decides what a
// refusal MEANS — and it is unchanged in behaviour: on any refusal at all, the
// caller's order is kept and the degrade is counted.
//
// The failure paths are the same three: the judge errors; the judge returns a number
// of scores that does not match the number of passages; or there was nothing to rank.
// Each returns the receiver.
//
// The whole set is returned, never a subset: the top rerankPicks by score first, in
// the judge's order, then every remaining candidate in the receiver's order. A
// reranker modifies a candidate list, it does not select one, and it must never empty
// a result set or fail a search.
func (c C) rerank(ctx context.Context, j Judge) (C, RerankOutcome) {
	// Fewer than two candidates cannot be reordered, and a nil judge is the shipped
	// configuration: absent, not broken. Neither is an attempt, so neither is counted.
	if j == nil || c.Len() < 2 || c.q.in.corpus == nil {
		return c, RerankOutcome{}
	}
	pool := c.head(rerankCandidates)
	passages := make([]string, 0, len(pool))
	for _, it := range pool {
		passages = append(passages, it.chunk.Text())
	}

	out := RerankOutcome{Calls: 1}
	scores, err := j.Rerank(ctx, c.q.in.phrase, passages)
	if err != nil {
		out.Degraded, out.Err = 1, err
		return c, out
	}
	if len(scores) != len(pool) {
		out.Degraded = 1
		out.Err = fmt.Errorf("search: judge scored %d passages of %d", len(scores), len(pool))
		return c, out
	}

	idx := make([]int, len(pool))
	for i := range idx {
		idx[i] = i
	}
	// A stable sort, so equal scores keep the retrieval order rather than an
	// arbitrary one: a backend that scores everything alike must reproduce the
	// input ranking exactly.
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	n := rerankPicks
	if n > len(idx) {
		n = len(idx)
	}

	promoted := make(map[string]bool, n)
	reordered := make([]Candidate, 0, c.Len())
	for _, i := range idx[:n] {
		promoted[pool[i].Key()] = true
		reordered = append(reordered, pool[i])
	}
	for _, it := range c.items {
		if !promoted[it.Key()] {
			reordered = append(reordered, it)
		}
	}

	// Every candidate here came out of this set, so the re-emission cannot fail and
	// there is no failure path left to degrade through: the only ways this method
	// keeps the caller's order are the three refusals above, which is the whole of
	// what the gate promises.
	//
	// What the re-emission also carries is WHICH candidates this was: the promotion is
	// the one fact about the order that no row can express, and the one rule downstream
	// that must not undo it (C.reading) is inside the path precisely so it can read this.
	judged := c.reEmitted(reordered)
	judged.promoted = promoted
	return judged, out
}
