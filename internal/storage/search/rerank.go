package search

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"sync"
)

// rerankPicks is how many the judge's verdict is allowed to promote. Five is what was
// measured; it comfortably covers the three slots a search reads automatically. Same
// value, same reason, as pkg/librarian's rerankPicks.
//
// It is not a width and it is not the expression's: it says how far a VERDICT may move a
// candidate, not how many candidates there are. What used to stand beside it was
// `rerankCandidates = 30`, which said how many the judge was SHOWN — and that is the
// expression's, and it is `limit`. See rerank.
const rerankPicks = 5

// Judge scores passages against a query, one score per passage in passage order,
// higher being more relevant.
//
// It is the same shape as llm.Ranker (pkg/librarian/llm, ranking.go), and every
// llm.Ranker satisfies it — deliberately, because this package must not import the
// librarian and cannot: internal/storage is in the root module and pkg/ is a separate
// module whose Anchor 4 invariant (internal/archlint/pkg_module_boundary_test.go)
// forbids the reverse edge. An interface named where it is USED is the seam that lets
// one implementation serve both without either package depending on the other.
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
	//
	// The caller that logs it is storage.FSGitStorage.noteJudgeOutcome, and it is the
	// only one. It reads the whole of this — Calls as well as Degraded — decides that a
	// refusal is a Warn and an ask is a Debug, and argues there why none of it becomes a
	// field on the answer. The complement, whether a judge was configured at all, is not
	// a search's fact and is said once by cmd/shoka at wiring time; the two together are
	// what makes the paragraph above true rather than aspirational.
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
// # What it is shown, and why that is `limit`
//
// The candidates the ANSWER can hold, and no more. A reranker reorders; it never adds, so
// a candidate past what the answer offers cannot reach a reader whatever the judge says
// about it — and showing it to the judge is asking a model about a document no answer can
// hold, and reading its words to be able to ask (C.located) is opening a file for the
// same. `rerankCandidates = 30` stood here and was exactly that: a width that let the
// judge see past the answer's own bound, three times over at the shipped default.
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
// The judge's own contract lives with the ranking role (pkg/librarian/llm, ranking.go):
// a ranking is one job on the ranking pool, bounded by the operator's request ceiling,
// and every unhappy path is an error rather than a partial result. What a particular
// provider does inside that — the cross-encoder provider's ONE pair per request and its
// verification re-read, which fails the call with llm.ErrJudgeNotReproducible when the
// server does not reproduce its own score — is that provider's. This method is the other
// half of the gate — the half that decides what a refusal MEANS — and it is unchanged in
// behaviour: on any refusal at all, the caller's order is kept and the degrade is
// counted.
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
	pool := c.head(additions(c.q.in.limit))
	passages := make([]string, 0, len(pool))
	for _, it := range pool {
		passages = append(passages, it.chunk.Text())
	}

	// What the judge already said about exactly this, in this field. A hit is not an
	// attempt: the outcome counts asks of the judge, and this did not ask.
	key := verdictKey(c.q.in.phrase, passages)
	scores, hit := c.q.in.verdicts.lookup(key)
	out := RerankOutcome{}
	if !hit {
		out.Calls = 1
		var err error
		scores, err = j.Rerank(ctx, c.q.in.phrase, passages)
		if err != nil {
			out.Degraded, out.Err = 1, err
			return c, out
		}
		if len(scores) != len(pool) {
			out.Degraded = 1
			out.Err = fmt.Errorf("search: judge scored %d passages of %d", len(scores), len(pool))
			return c, out
		}
		// A VERDICT is kept; a refusal is not. Both failures above return before this
		// line, so a judge that was unreachable once is asked again rather than
		// remembered as unreachable for as long as the field lives.
		c.q.in.verdicts.keep(key, scores)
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

// verdicts is what the judge has already said, in one field.
//
// # What it is for
//
// A loop re-issues the same question. The trajectory measured on 2026-08-04 made nine
// searches over six distinct questions, and pkg/librarian's reranker held a cache for
// exactly that reason — one that went with it when the stage moved inside the path. This
// is that cache, where the stage now is.
//
// # What makes two lookups the same
//
// The FIELD and the PASSAGES. The field is implicit: this value is the field's own, so
// two questions of different corpora, different phrasings or different date ranges never
// reach the same one — there is no key for that because there is no way to ask. What is
// keyed is the exact sequence of passages the judge would be shown, in the order it would
// be shown them, under the phrase it would be shown them with.
//
// That is the whole of what determines a verdict, so it is the whole of the key. A
// question whose candidate set differs — one more document indexed between two asks, a
// narrower window, a different half's contribution — produces a different sequence and
// therefore a different key, and the judge is asked again. It has to be: the verdict is
// over a SET, one score per passage in passage order, and reusing it for a set of a
// different shape would be attributing scores to documents nothing scored.
//
// # Only a verdict is kept
//
// A refusal is not cached. A judge that errored, or that scored the wrong number of
// passages, degraded THIS attempt; caching that would turn one unreachable moment into a
// field-long outage, which is the opposite of what a degrade means here.
type verdicts struct {
	mu sync.Mutex
	by map[string][]float64
}

// verdictKey is the sequence of passages the judge would be shown, under the phrase it
// would be shown them with, reduced to a digest.
//
// Length-prefixed, so no arrangement of passage boundaries can be spelled two ways: two
// different sets whose concatenations happen to coincide would otherwise share a key and
// one would be answered with the other's scores.
func verdictKey(phrase string, passages []string) string {
	h := sha256.New()
	var n [8]byte
	write := func(s string) {
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		io.WriteString(h, s)
	}
	write(phrase)
	for _, p := range passages {
		write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// lookup is what the judge said about this exact question and these exact passages, if it
// has already said it in this field.
//
// The returned slice is a copy. The caller sorts an index over it and nothing more, but a
// cache that handed out its own storage would be one aliasing bug away from a second ask
// being answered with a mutated verdict.
func (v *verdicts) lookup(key string) ([]float64, bool) {
	if v == nil {
		return nil, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	got, ok := v.by[key]
	if !ok {
		return nil, false
	}
	out := make([]float64, len(got))
	copy(out, got)
	return out, true
}

// keep records a verdict. It copies for the same reason lookup does.
func (v *verdicts) keep(key string, scores []float64) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.by == nil {
		v.by = make(map[string][]float64, 4)
	}
	held := make([]float64, len(scores))
	copy(held, scores)
	v.by[key] = held
}
