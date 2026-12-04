package search

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"sync"
)

// Judge is the last word on the ORDER of a set's candidates: it is shown the candidates
// the answer can hold and says how relevant each is.
//
// # It is shown the CANDIDATES, and that is the whole of this seam's history
//
// Until 2026-09-08 this was `Rerank(ctx, query string, passages []string) ([]float64,
// error)`: the stage flattened its candidates to strings, handed the strings over, and
// read numbers back by position. A judge could therefore not see what it was ranking —
// not the document, not the part, and not the vector the index had already measured for
// that part — and a judge that ranks by MEANING was obliged to embed every passage again
// to recover what the set was already carrying.
//
// The stage's real signature is Rerank(CTX, C) → C (see C.rerank), so this is what a
// stage of that shape can offer a provider: the candidates themselves. What each
// implementation reads of one is its own business — the four ranking services read the
// words (see Sending), the hypothetical judge reads the vector (see Hypothetical) — and
// a seam carrying both, as one struct with a field one of them ignores, would be a union
// rather than an abstraction.
//
// # What it returns, and why it is not one number per candidate
//
// A judgement about a set is a set of judgements about candidates, and a judge may
// legitimately have nothing to say about one of them: the hypothetical judge scores what
// the vector index measured, and a document the index does not hold is not a document it
// can rank. A dense []float64 cannot say "I did not score this one" without inventing a
// number that looks measured. So a Score names its candidate.
//
// The rules the stage holds, whatever the judge:
//
//   - every Score names a candidate that was GIVEN, and no candidate twice;
//   - a scale is the judge's own — the numbers are compared only with one another, inside
//     one verdict, so a logit and a cosine rank the same set the same way;
//   - an error means "keep the order you had", and no scores at all is one: a judge that
//     ranked nothing did not rank.
type Judge interface {
	Rank(ctx context.Context, phrase string, cs []Candidate) ([]Score, error)
}

// Score is what a judge said about one candidate: which one, and how relevant.
//
// At is the candidate's position in the slice the judge was given — not a rank, not a
// place in an output order. The judge may return its scores in any order it likes; the
// stage reads At and nothing else about the arrangement.
type Score struct {
	At    int
	Value float64
}

// Passages is a service that scores TEXT against a query: one score per passage, in
// passage order, higher being more relevant. It is llm.Ranker's shape
// (pkg/librarian/llm, ranking.go) and it is named here because this is where it is used —
// this package declares what it needs and Shoka satisfies it.
//
// It is the seam of the four ranking SERVICES, and it is the old Judge unchanged, because
// for them it was never wrong: a cross-encoder server, Voyage, Cohere and Google's Ranking
// API all take a query and a list of documents and return a number per document. What was
// wrong was that this was also the STAGE's signature.
type Passages interface {
	Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// Sending is the judge that sends a set's words to such a service: it projects each
// candidate to the words at the position it names, calls the service, and pairs the dense
// answer back with the positions it was asked about.
//
// It is written once, here, so that "these providers need the text and nothing else" is a
// fact stated in one place rather than a field four implementations ignore. A nil service
// is no judge at all, which is the shipped configuration, and is returned as a nil Judge
// so that the stage's own "absent, not broken" test keeps working.
func Sending(p Passages) Judge {
	if p == nil {
		return nil
	}
	return sending{to: p}
}

type sending struct{ to Passages }

// Rank projects, sends and pairs back. The service's contract is one score per passage in
// passage order, so a reply of any other length is refused here — the count check is the
// SERVICE's, because it promised all of them, and it stays where the promise is.
func (s sending) Rank(ctx context.Context, phrase string, cs []Candidate) ([]Score, error) {
	passages := make([]string, len(cs))
	for i, it := range cs {
		passages[i] = it.chunk.Text()
	}
	values, err := s.to.Rerank(ctx, phrase, passages)
	if err != nil {
		return nil, err
	}
	if len(values) != len(passages) {
		return nil, fmt.Errorf("search: the ranking service scored %d passages of %d", len(values), len(passages))
	}
	scores := make([]Score, len(values))
	for i, v := range values {
		scores[i] = Score{At: i, Value: v}
	}
	return scores, nil
}

// Close retires the service behind this judge, when it is the kind of thing that has one.
// The owner that replaces a judge on a reload calls Close on what it is replacing, and
// what needs retiring is the pooled ranker inside — a ranking still queued through it
// fails without being sent.
func (s sending) Close() error {
	if c, ok := s.to.(io.Closer); ok {
		return c.Close()
	}
	return nil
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

// rerank asks the judge to reorder the set, and returns the caller's order unchanged if
// it will not.
//
//	Rerank(CTX, C) → C
//
// # CTX is the receiver's, not a parameter
//
// The stage takes the context and the candidate set and returns the candidate set. CTX —
// the field (field.go) — is what the receiver already carries, and it is where the judge
// comes from: `c.q.in.corpus.Judge()`, the way every other stage reaches outward. Passing
// CTX beside C would let a caller hand a set from one field to another field's stage,
// which is the one mistake this package is built to refuse (sameField, ErrNoCorpus, an
// unexported gate), so the two travel as one value that cannot disagree with itself.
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
// # The candidates are handed over as they are
//
// Each one carries the words at the position it names — taken by the retrieval that found
// it, from the document it had open — and the vector the index measured for that position,
// when the index holds the document (document.Chunk.Vector). Nothing is read, resolved,
// asked for or embedded here.
//
// It used to be a []string built from those same candidates, which is why a judge that
// ranks by meaning had to embed them all over again; and before that it was a function the
// caller supplied, which reached into the result set the caller was assembling on the side.
//
// # The gate this preserves
//
// The judge's own contract is Judge, above: every Score names a candidate that was given,
// no candidate twice, and any error means "keep the order you had". What a particular
// provider does inside that — the cross-encoder provider's ONE pair per request and its
// verification re-read, which fails the call with llm.ErrJudgeNotReproducible when the
// server does not reproduce its own score — is that provider's. This method is the other
// half of the gate — the half that decides what a refusal MEANS — and it is unchanged in
// behaviour: on any refusal at all, the caller's order is kept and the degrade is counted.
//
// The failure paths are the same three: the judge errors; the judge's scores do not name
// the candidates it was given, or name one twice, or name none at all; or there was
// nothing to rank. Each returns the receiver.
//
// The whole set is returned, never a subset. The pool is reordered by byBonus — retrieval's
// order, plus a bonus for each place the judge raised a candidate — and every candidate
// past the pool follows in the receiver's order. A judge that placed a candidate lower
// than retrieval did takes nothing from it. A reranker modifies a candidate list, it does
// not select one, and it must never empty a result set or fail a search.
//
// # What "promoted" means
//
// A candidate is promoted when its place after this stage is above its place before it.
// That is the one fact C.reading reads, to decline spending a recency place on a seat the
// judge raised. A candidate retrieval already had at the top and the judge left there is
// not promoted; one the judge could only have kept in place is not either.
func (c C) rerank(ctx context.Context) (C, RerankOutcome) {
	// Fewer than two candidates cannot be reordered, and a nil judge is the shipped
	// configuration: absent, not broken. Neither is an attempt, so neither is counted.
	if c.q.in.corpus == nil || c.Len() < 2 {
		return c, RerankOutcome{}
	}
	j := c.q.in.corpus.Judge()
	if j == nil {
		return c, RerankOutcome{}
	}
	pool := c.head(additions(c.q.in.limit))

	// What the judge already said about exactly this, in this field. A hit is not an
	// attempt: the outcome counts asks of the judge, and this did not ask.
	key := verdictKey(c.q.in.phrase, pool)
	scores, hit := c.q.in.verdicts.lookup(key)
	out := RerankOutcome{}
	if !hit {
		out.Calls = 1
		var err error
		scores, err = j.Rank(ctx, c.q.in.phrase, pool)
		if err != nil {
			out.Degraded, out.Err = 1, err
			return c, out
		}
		if err := scoresName(scores, len(pool)); err != nil {
			out.Degraded, out.Err = 1, err
			return c, out
		}
		// A VERDICT is kept; a refusal is not. Both failures above return before this
		// line, so a judge that was unreachable once is asked again rather than
		// remembered as unreachable for as long as the field lives.
		c.q.in.verdicts.keep(key, scores)
	}

	// The judge's order over what it scored. Sorted by position first so that the
	// stable sort below has the RECEIVER's order to be stable about — a judge may
	// return its scores in any arrangement, and two candidates it scored alike must
	// keep the retrieval order rather than the reply's.
	ranked := make([]Score, len(scores))
	copy(ranked, scores)
	sort.SliceStable(ranked, func(a, b int) bool { return ranked[a].At < ranked[b].At })
	sort.SliceStable(ranked, func(a, b int) bool { return ranked[a].Value > ranked[b].Value })
	place := make([]int, len(pool))
	for i := range place {
		place[i] = -1
	}
	for r, s := range ranked {
		place[s.At] = r
	}

	order := byBonus(place)
	reordered := make([]Candidate, 0, c.Len())
	promoted := make(map[string]bool, len(pool))
	for final, f := range order {
		reordered = append(reordered, pool[f])
		if final < f {
			promoted[pool[f].Key()] = true
		}
	}
	reordered = append(reordered, c.items[len(pool):]...)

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

// byBonus orders a pool by retrieval's order PLUS a bonus for what the judge raised, and
// returns the pool's positions in the order they now stand. place[f] is the judge's place
// for the candidate at fused place f, or -1 when it did not score that one.
//
//	A(p)  = 1 / (rrfK + p + 1)                 what a fused place p is worth
//	s     = (A(0) - A(P-1)) / (P-1)            the mean step per place over a pool of P
//	score = A(f) + s * max(0, f - r)           f the fused place, r the judge's place
//
// Ties are broken by fused place. A candidate the judge placed LOWER than retrieval did
// gains nothing and loses nothing — max(0, f-r) is zero — and one it did not score is
// treated the same way. The judge's verdict can therefore only add.
//
// # Why the candidate at place 1 cannot be passed, for any P and any rrfK
//
// The factor on the bonus is 1 — it is not a setting, it is the largest factor for which
// this holds. Take a candidate at fused place f, 0 < f <= P-1. The most it can be given is
// the bonus of being placed first, r = 0, so its score is at most
//
//	g(f) = A(f) + s*f.
//
// The candidate at place 1 (f = 0) has score A(0) whatever the judge said of it, because
// max(0, 0-r) = 0. So place 1 is passed only if g(f) > A(0) for some f in 1..P-1.
//
// A(x) = 1/(rrfK+x+1) is convex on x > -(rrfK+1), hence so is g, which is A plus a line.
// A convex function on an interval is at most the larger of its values at the ends, and
//
//	g(0)   = A(0)
//	g(P-1) = A(P-1) + s*(P-1) = A(P-1) + A(0) - A(P-1) = A(0)
//
// by the definition of s. So g(f) <= A(0) for every f in 0..P-1: no raised candidate
// scores above place 1. Equality is possible only at f = P-1, where g is exactly A(0),
// and there the tie goes to the lower fused place, which is place 1. The argument uses
// only that A is convex and decreasing; P >= 2 is needed for s to exist and the stage
// does not run on fewer. A larger factor on the bonus breaks it at f = P-1.
//
// Floating point would make the equality at f = P-1 a coin toss — A(P-1) + s*(P-1) can
// round above A(0) — so the scores are exact rationals. A pool is at most the answer's
// width, so the cost is nothing.
func byBonus(place []int) []int {
	p := len(place)
	a := func(x int) *big.Rat { return big.NewRat(1, int64(rrfK+x+1)) }
	step := new(big.Rat).Sub(a(0), a(p-1))
	step.Quo(step, big.NewRat(int64(p-1), 1))
	score := make([]*big.Rat, p)
	for f := range score {
		score[f] = a(f)
		if r := place[f]; r >= 0 && f > r {
			bonus := new(big.Rat).Mul(step, big.NewRat(int64(f-r), 1))
			score[f].Add(score[f], bonus)
		}
	}
	order := make([]int, p)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(x, y int) bool { return score[order[x]].Cmp(score[order[y]]) > 0 })
	return order
}

// scoresName checks that a verdict is about the set it was asked about: every score names
// a candidate that was given, no candidate is named twice, and at least one was scored.
//
// Partial is legitimate and complete is not required — a judge that ranks by a measurement
// the index made has nothing to say about a document the index has not measured — but
// EMPTY is not: a judge that scored none of them did not rank, and treating that as a
// verdict would cache an empty answer and report a degrade as a success.
func scoresName(scores []Score, given int) error {
	if len(scores) == 0 {
		return fmt.Errorf("search: judge scored none of %d candidates", given)
	}
	seen := make([]bool, given)
	for _, s := range scores {
		if s.At < 0 || s.At >= given {
			return fmt.Errorf("search: judge scored candidate %d of %d", s.At, given)
		}
		if seen[s.At] {
			return fmt.Errorf("search: judge scored candidate %d twice", s.At)
		}
		seen[s.At] = true
	}
	return nil
}

// verdicts is what the judge has already said, in one field.
//
// # What it is for
//
// A caller may re-issue the same question. The trajectory measured on 2026-08-04 (the
// composing loop, since removed) made nine searches over six distinct questions, and pkg/librarian's reranker held a cache for
// exactly that reason — one that went with it when the stage moved inside the path. This
// is that cache, where the stage now is.
//
// # What makes two lookups the same
//
// The FIELD and the CANDIDATES. The field is implicit: this value is the field's own, so
// two questions of different corpora, different phrasings or different date ranges never
// reach the same one — there is no key for that because there is no way to ask. What is
// keyed is the exact sequence of candidates the judge would be SHOWN, in the order it
// would be shown them, under the phrase it would be shown them with — and a candidate as
// a judge sees it is its words AND the vector the index measured for it (verdictKey).
//
// That is the whole of what determines a verdict, so it is the whole of the key. A
// question whose candidate set differs — one more document indexed between two asks, a
// narrower window, a different half's contribution, a document re-embedded between two
// asks — produces a different sequence and therefore a different key, and the judge is
// asked again. It has to be: the verdict is over a SET, and reusing it for a set of a
// different shape would be attributing scores to documents nothing scored.
//
// # Only a verdict is kept
//
// A refusal is not cached. A judge that errored, or whose scores did not name the
// candidates it was given, degraded THIS attempt; caching that would turn one unreachable
// moment into a field-long outage, which is the opposite of what a degrade means here.
type verdicts struct {
	// lock-scope: store, memory
	mu sync.Mutex
	by map[string][]Score
}

// verdictKey is the sequence of candidates the judge would be shown, as it would see
// them, under the phrase it would be shown them with, reduced to a digest.
//
// # Text and vector both, because both are what a judge is shown
//
// It used to key the passages alone, which was the whole of what the seam then carried.
// A judge is now shown the vector the index measured too, and a verdict is a function of
// everything the judge is shown: a document re-embedded between two asks — same words,
// new vector — would otherwise be answered with the verdict taken before the re-embedding,
// which is a score attributed to a measurement that no longer exists.
//
// Length-prefixed, so no arrangement of boundaries can be spelled two ways: two different
// sets whose concatenations happen to coincide would otherwise share a key and one would be
// answered with the other's scores. A vector is written as its width and then its values as
// IEEE-754 bits, big-endian — canonical, so two equal vectors always hash alike — and a
// candidate carrying none is written as a width of zero, which no vector has.
func verdictKey(phrase string, cs []Candidate) string {
	h := sha256.New()
	var n [8]byte
	writeUint := func(v uint64) {
		binary.BigEndian.PutUint64(n[:], v)
		h.Write(n[:])
	}
	write := func(s string) {
		writeUint(uint64(len(s)))
		io.WriteString(h, s)
	}
	write(phrase)
	for _, it := range cs {
		write(it.chunk.Text())
		v := it.chunk.Vector()
		if v == nil {
			writeUint(0)
			continue
		}
		values := v.Values()
		writeUint(uint64(len(values)))
		for _, f := range values {
			writeUint(math.Float64bits(f))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// lookup is what the judge said about this exact question and these exact candidates, if
// it has already said it in this field.
//
// The returned slice is a copy. The caller sorts it and nothing more, but a cache that
// handed out its own storage would be one aliasing bug away from a second ask being
// answered with a mutated verdict.
func (v *verdicts) lookup(key string) ([]Score, bool) {
	if v == nil {
		return nil, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	got, ok := v.by[key]
	if !ok {
		return nil, false
	}
	out := make([]Score, len(got))
	copy(out, got)
	return out, true
}

// keep records a verdict. It copies for the same reason lookup does.
func (v *verdicts) keep(key string, scores []Score) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.by == nil {
		v.by = make(map[string][]Score, 4)
	}
	held := make([]Score, len(scores))
	copy(held, scores)
	v.by[key] = held
}
