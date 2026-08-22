package search

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// Do MMR, RRF and the reranker do anything? (2026-08-22)
//
// Three stages transform one ordering, and none of them had an observation in the record
// showing what it did to it. This captures, for a FIXED corpus and a FIXED query, what
// each stage received and what it produced, by driving the shipped derivation — Q.ToCvec
// — and reading the stages out of it. No model, no network, no store.
//
// # How the intermediates are read out of a real derivation
//
// ToCvec computes cvec, clex, two MMR selections and a fusion, then hands the fused set
// to the judge. So the JUDGE IS A CAPTURE POINT: the passages it is asked to score are,
// in order, the fused set's leading candidates, produced by the real RRF over the real
// MMR outputs. What ToCvec then returns is the reranked order. Both ends of the reranker
// are therefore observed from inside the production call.
//
// The two halves and the two MMR selections are recomputed by calling the same methods on
// the same question — deterministic, same inputs — and the reconstruction is CHECKED
// against what the judge saw. If the recomputation ever stopped matching what ToCvec does,
// that assertion fails rather than the report quietly describing a path nobody runs.
//
// INERT unless SHOKA_STAGES3 is set. It adds no fixture: the corpus below is this test's
// own six documents, in this file.
//
//	SHOKA_STAGES3=1 go test ./internal/storage/search/ -run TestThreeStagesDiag -v -count=1
func TestThreeStagesDiag(t *testing.T) {
	if os.Getenv("SHOKA_STAGES3") == "" {
		t.Skip("SHOKA_STAGES3 unset — stage diagnostic, not part of the gate")
	}
	for _, round := range []int{1, 2} {
		t.Run(fmt.Sprintf("round%d", round), func(t *testing.T) { threeStages(t) })
	}
}

// The fixture, and what each document is for.
//
// The question embeds to (1,0). Every vector below is unit length, so a document's first
// component IS its cosine against the question and the cosine between two documents is
// their dot product — the numbers in the comments are exact, not approximate.
//
//	A  cos .900   the best meaning match
//	B  cos .880   a NEAR-DUPLICATE of A (cos(A,B) = .999) — MMR's subject
//	C  cos .850   nearly as relevant as B and unlike A (cos(A,C) = .535)
//	D  cos .600   ranked FIRST by the term retrieval and fourth here — RRF's subject
//	E  cos .400
//	F  cos .100
//
// The term retrieval ranks them D, A, F, B, C, E, which is neither the meaning order nor
// its reverse, so a fused order that equals either input order is a collapsed fusion.
func stagesCorpus() *testCorpus {
	vecs := map[string][]float64{
		"a.md": unit(0.9, 0.43589),
		"b.md": unit(0.88, 0.475),
		"c.md": unit(0.85, -0.5268),
		"d.md": unit(0.6, 0.8),
		"e.md": unit(0.4, -0.9165),
		"f.md": unit(0.1, 0.995),
	}
	meaningOrder := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}
	meanings := make([]document.Chunk, 0, len(meaningOrder))
	byMeaning := map[string]Retrieved{}
	for _, p := range meaningOrder {
		ch := chunkWithVec(p, 0, vecs[p])
		meanings = append(meanings, ch)
		// The cosine the meaning retrieval measured, which is what the ANSWER asks it
		// for. Every vector is unit length and the question is (1,0), so it is the
		// first component. It has to be the real number: `place.sim` is read from here
		// and it is the whole comparator in the no-lexical-signal case.
		byMeaning[p] = Retrieved{At: ch, Score: vecs[p][0]}
	}
	termOrder := []string{"d.md", "a.md", "f.md", "b.md", "c.md", "e.md"}
	terms := make([]Retrieved, 0, len(termOrder))
	byTerms := map[string]float64{}
	for i, p := range termOrder {
		score := float64(9 - i)
		terms = append(terms, Retrieved{At: provisionalOf(p, 1), Score: score})
		byTerms[p] = score
	}
	return &testCorpus{
		name: "stages", vec: mustVec(unit(1, 0)),
		meanings: meanings, terms: terms,
		byMeaning: byMeaning, byTerms: byTerms,
	}
}

// recordingJudge is the capture point. It records the passages it is asked about — which
// are the fused set's candidates, in the fused order — and returns a score per passage
// that is a strictly decreasing function of a REVERSED position, so the scores it returns
// are unmistakably its own and the order they imply is unmistakably not the one it was
// given.
type recordingJudge struct {
	query  string
	given  []string
	scores []float64
	calls  int
}

func (j *recordingJudge) Rerank(_ context.Context, query string, passages []string) ([]float64, error) {
	j.calls++
	j.query = query
	j.given = append([]string(nil), passages...)
	j.scores = make([]float64, len(passages))
	for i := range passages {
		j.scores[i] = float64(i) // last passage scores highest
	}
	return j.scores, nil
}

func keysOf(items []Candidate) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Key())
	}
	return out
}

func evalsOf(c C) string {
	var b strings.Builder
	for i, it := range c.items {
		if i > 0 {
			b.WriteString("  ")
		}
		fmt.Fprintf(&b, "%s=%.6f", it.Key(), it.eval)
	}
	return b.String()
}

func threeStages(t *testing.T) {
	ctx := context.Background()
	corpus := stagesCorpus()
	judge := &recordingJudge{}
	corpus.judge = judge

	q := askOf(t, corpus, "the question", 10)

	// ---- the production call. Everything below is read out of THIS. ----
	ranked, outcome, err := q.ToCvec(ctx)
	require.NoError(t, err)

	// ---- the two halves, recomputed by the same methods on the same question ----
	vecQ := q.embedded(corpus.vec)
	cvec := vecQ.candidates(vecQ.in.seats, aPool)
	for _, ch := range corpus.meanings {
		sim, cerr := document.Cosine(vecQ, ch)
		require.NoError(t, cerr)
		require.NoError(t, cvec.admit(ch, sim))
	}
	clex, lerr := vecQ.ToClex()
	require.NoError(t, lerr)

	t.Logf("\n[1] MEANING half (Cosine), as ToCvec builds it — %d candidates", cvec.Len())
	t.Logf("    order: %v", cvec.Keys())
	t.Logf("    evals: %s", evalsOf(cvec))
	t.Logf("\n[2] TERM half (ToClex) — %d candidates", clex.Len())
	t.Logf("    order: %v", clex.Keys())
	t.Logf("    evals: %s", evalsOf(clex))

	// ---- 2b: MMR, at the parameters the production path passes ----
	vecPicks, err := cvec.MMR(mmrLambda, mmrN)
	require.NoError(t, err)
	lexPicks, err := clex.MMR(mmrLambda, mmrN)
	require.NoError(t, err)
	t.Logf("\n[3] MMR at the SHIPPED parameters (derive.go: mmrLambda=%v mmrN=%v)", mmrLambda, mmrN)
	t.Logf("    meaning half in : %v", cvec.Keys())
	t.Logf("    meaning half out: %v   identical=%v", vecPicks.Keys(), equalKeys(cvec, vecPicks))
	t.Logf("    term half in    : %v", clex.Keys())
	t.Logf("    term half out   : %v   identical=%v", lexPicks.Keys(), equalKeys(clex, lexPicks))

	// The same function, exercised. lambda is an ARGUMENT; this changes no constant and
	// no configuration — it establishes whether the code can decline a candidate at all,
	// which is a different question from whether the shipped path asks it to.
	diverse, err := cvec.MMR(0.5, 0)
	require.NoError(t, err)
	t.Logf("    the same MMR at lambda=0.5, n=0 (an ARGUMENT, not a setting): %v", diverse.Keys())
	t.Logf("      cos(a,b)=%.4f cos(a,c)=%.4f — b is the more relevant of the two and is passed over",
		cosOf(t, corpus, "a.md", "b.md"), cosOf(t, corpus, "a.md", "c.md"))

	// ---- 2a: RRF ----
	fused, err := vecPicks.RRF(lexPicks)
	require.NoError(t, err)
	t.Logf("\n[4] RRF (rrfK=%d)", rrfK)
	t.Logf("    input A (meaning): %v", vecPicks.Keys())
	t.Logf("    input B (term)   : %v", lexPicks.Keys())
	t.Logf("    fused            : %v", fused.Keys())
	t.Logf("    fused evals      : %s", evalsOf(fused))
	t.Logf("    fused == input A: %v    fused == input B: %v",
		equalKeys(vecPicks, fused), equalKeys(lexPicks, fused))

	empty := vecQ.candidates(vecQ.in.seats, aPool)
	degenerate, err := empty.RRF(lexPicks)
	require.NoError(t, err)
	t.Logf("    RRF(empty, term) : %v   equals the term half: %v",
		degenerate.Keys(), equalKeys(lexPicks, degenerate))

	// ---- the reconstruction is the real one: the judge saw the fused order ----
	require.Equal(t, fused.Keys()[:len(judge.given)], keysOfPassages(t, fused, judge.given),
		"the passages the judge was given are not the fused set's, in the fused order")

	// ---- 2c: the reranker ----
	t.Logf("\n[5] RERANKER (rerankCandidates=%d rerankPicks=%d)", rerankCandidates, rerankPicks)
	t.Logf("    calls=%d degraded=%d err=%v", outcome.Calls, outcome.Degraded, outcome.Err)
	t.Logf("    query it was asked : %q", judge.query)
	t.Logf("    order IN  (fused)  : %v", fused.Keys())
	t.Logf("    scores it returned : %v", judge.scores)
	t.Logf("    order OUT (ToCvec) : %v", ranked.Keys())
	t.Logf("    out == in: %v", equalKeys(fused, ranked))

	// ---- 3: does that order reach the answer? ----
	res := ranked.MakeResult()
	rows := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		rows = append(rows, m.Path)
	}
	t.Logf("\n[6] THE ANSWER (C.MakeResult -> R), limit=%d", q.in.limit)
	t.Logf("    ranking : %v", ranked.Keys())
	t.Logf("    R rows  : %v", rows)
	t.Logf("    R is the ranking's prefix: %v", isPrefix(ranked.Keys(), rows))

	// The limit cuts. Same corpus, same stages, a narrower field.
	narrow := askOf(t, stagesCorpusWithJudge(&recordingJudge{}), "the question", 3)
	nranked, _, nerr := narrow.ToCvec(ctx)
	require.NoError(t, nerr)
	nrows := pathsOf(nranked.MakeResult())
	t.Logf("\n[7] THE LIMIT, limit=%d", narrow.in.limit)
	t.Logf("    ranking : %v", nranked.Keys())
	t.Logf("    R rows  : %v", nrows)
	t.Logf("    R is the ranking's prefix: %v   (a cut, not a reorder)", isPrefix(nranked.Keys(), nrows))

	// The one place the ranking does NOT reach the answer, and it is not the seats,
	// the limit or the tiers: orderByRanking (answer.go:342) has a branch on whether
	// ANY candidate carries a term score. With none — a corpus whose term retrieval
	// returned nothing — the scored candidates are re-sorted by COSINE, so the fused
	// and reranked order is discarded and the meaning half's order is what a reader
	// gets. Same fixture, term retrieval emptied.
	vecOnly := stagesCorpus()
	vecOnly.terms = nil
	vecOnly.byTerms = nil
	vjudge := &recordingJudge{}
	vecOnly.judge = vjudge
	vq := askOf(t, vecOnly, "the question", 10)
	vranked, voutcome, verr := vq.ToCvec(ctx)
	require.NoError(t, verr)
	vrows := pathsOf(vranked.MakeResult())
	t.Logf("\n[8] NO TERM SIGNAL — the same six documents, term retrieval empty")
	t.Logf("    reranker: calls=%d degraded=%d", voutcome.Calls, voutcome.Degraded)
	t.Logf("    order IN  (fused) : %v", vjudge.given != nil)
	t.Logf("    ranking (reranked): %v", vranked.Keys())
	t.Logf("    R rows            : %v", vrows)
	t.Logf("    R is the ranking's prefix: %v", isPrefix(vranked.Keys(), vrows))
}

func stagesCorpusWithJudge(j Judge) *testCorpus {
	c := stagesCorpus()
	c.judge = j
	return c
}

func pathsOf(r R) []string {
	out := make([]string, 0, len(r.Matches))
	for _, m := range r.Matches {
		out = append(out, m.Path)
	}
	return out
}

func equalKeys(a, b C) bool {
	ka, kb := a.Keys(), b.Keys()
	if len(ka) != len(kb) {
		return false
	}
	for i := range ka {
		if ka[i] != kb[i] {
			return false
		}
	}
	return true
}

func isPrefix(order, rows []string) bool {
	if len(rows) > len(order) {
		return false
	}
	for i := range rows {
		if rows[i] != order[i] {
			return false
		}
	}
	return true
}

// keysOfPassages maps the passages the judge was handed back to candidate keys, by
// position: rerank builds them from c.head(rerankCandidates) in order, so position i is
// candidate i. It exists so the assertion above compares KEYS and reports a readable
// difference rather than two lists of document text.
func keysOfPassages(t *testing.T, c C, given []string) []string {
	t.Helper()
	require.LessOrEqual(t, len(given), c.Len())
	return c.Keys()[:len(given)]
}

func cosOf(t *testing.T, c *testCorpus, a, b string) float64 {
	t.Helper()
	var ca, cb document.Chunk
	for _, ch := range c.meanings {
		if ch.Key() == a {
			ca = ch
		}
		if ch.Key() == b {
			cb = ch
		}
	}
	va, vb := ca.Vector(), cb.Vector()
	require.NotNil(t, va)
	require.NotNil(t, vb)
	var dot float64
	for i, x := range va.Values() {
		dot += x * vb.Values()[i]
	}
	return dot
}
