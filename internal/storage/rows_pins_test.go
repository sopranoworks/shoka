package storage

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The wiring pins (2026-08-22 directive §1), judged at R.
//
// Each one puts a corpus in front of the DOOR, asks a question through it, and asserts on
// the rows that come back. None of them calls MMR, RRF or the reranker, and none reaches
// into a set to inspect it — which is the difference between these and the pins they
// replace. A pin that drives ToCvec is itself a caller of the stage, so it cannot observe
// the thing the whole exercise was about: whether the SHIPPED path exercises the stage.
//
// What replaced what is in the report (2026-08-22 §1e).

// pinRows is the paths of an answer's rows, in the order the answer offers them.
func pinRows(res HybridSearchResult) []string {
	out := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		out = append(out, m.Path)
	}
	return out
}

// pinConeVec is a unit vector at cosine `c` from the query axis, leaning on its own
// private axis. Two of them are at cosine c1*c2 from each other, so a document is exactly
// as similar to another as their relevances multiply — a cone around the question.
func pinConeVec(dims, axis int, c float64) []float64 {
	v := make([]float64, dims)
	v[0] = c
	v[axis] = math.Sqrt(1 - c*c)
	return v
}

// ---------------------------------------------------------------------------
// §1a — redundancy
// ---------------------------------------------------------------------------

// The corpus, by construction. Sixty documents, all of which answer the question:
//
//	THIRTY THAT AGREE   a_i = 0.60·q + √0.54·v + √0.10·b_i
//	                    Every one at cosine 0.60 from the question, and at cosine 0.90
//	                    from each OTHER — they share the direction v, which is what
//	                    "saying the same thing in different words" is here. 0.90 is
//	                    inside the band the 2026-08-22 lambda measurement found the real
//	                    decisions in (0.86–0.94); it is nowhere near a duplicate.
//
//	THIRTY THAT DIFFER  d_j = c_j·q + √(1−c_j²)·g_j,  c_j = 0.590 − 0.004·j
//	                    Each on a private axis, so d_i and d_j are at cosine c_i·c_j —
//	                    between 0.22 and 0.35. They differ from each other, and they
//	                    differ from the agreeing thirty (cosine 0.60·c_j, 0.28–0.35).
//
// Every c_j is below 0.60, so the relevance order puts all thirty agreeing documents
// above all thirty differing ones — and above the similarity floor, so all sixty are
// retrieved. The window is 2 × 30 seats = 60, which is the whole corpus, so what the
// answer holds is decided by the SELECTION and by nothing else.
//
// None of the query's words occurs in any document, so the term half retrieves nothing and
// the substring walk finds nothing. RRF(∅, X) = X, and the rows are the meaning half's
// selection — which is what this pin is about.
const (
	pinRedundantDims  = 62
	pinRedundantQuery = "azimuthal quiescence"
)

func pinAgreeingVec(i int) []float64 {
	v := make([]float64, pinRedundantDims)
	v[0], v[1], v[2+i] = 0.6, math.Sqrt(0.54), math.Sqrt(0.10)
	return v
}

func pinDifferingCos(j int) float64 { return 0.590 - 0.004*float64(j) }

func pinDifferingVec(j int) []float64 {
	return pinConeVec(pinRedundantDims, 32+j, pinDifferingCos(j))
}

// pinRedundancyCorpus writes the sixty documents and indexes them, and returns the store.
func pinRedundancyCorpus(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: pinRedundantDims, vec: map[string][]float64{
		pinRedundantQuery: pinConeVec(pinRedundantDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: pinRedundantDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	put := func(path, body string, v []float64) {
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0, document.Span{StartLine: 0, EndLine: 1}, v)}))
	}
	for i := 0; i < 30; i++ {
		put(fmt.Sprintf("agree-%02d.md", i),
			fmt.Sprintf("the harbour lamp was relit, told again in wording %d", i), pinAgreeingVec(i))
	}
	for j := 0; j < 30; j++ {
		put(fmt.Sprintf("differ-%02d.md", j),
			fmt.Sprintf("a separate matter entirely, subject %d, sharing nothing", j), pinDifferingVec(j))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// TestTheAnswerIsNotThirtyWaysOfSayingOneThing is §1a, and it replaces
// TestMMRFillsTheSeatsFromTheWindow.
//
// The one it replaces drove ToCvec and asserted three counts and one declined near-copy at
// cosine 0.9988. Both of those are weaker than they look: a pin that CALLS the stage cannot
// observe that the shipped path calls it, and a near-copy at 0.9988 is declined at every
// lambda in (0,1] — so the assertion was satisfied by any setting and protected nothing.
//
// This one asks the door a question and reads the rows.
//
//	failing at lambda = 1.0    the rows are the thirty that agree: thirty ways of saying
//	                           one thing, which is the failure the whole window-and-fill
//	                           design exists to prevent
//	failing at lambda = 0.0    the selection walks away from relevance: the most relevant
//	                           of the differing documents is dropped, and the least
//	                           relevant is offered second
//
// DEMONSTRATED (2026-08-22 §1a), with mmrLambda set to each in turn and restored to 0.7:
//
//	mmrLambda = 1.0
//	--- FAIL: TestTheAnswerIsNotThirtyWaysOfSayingOneThing/the_rows_are_not_thirty_ways_of_saying_one_thing
//	    Error: "0" is not greater than or equal to "16"
//	    Messages: the answer is thirty documents that agree with each other; the ranking
//	              returned a page of one document
//
//	mmrLambda = 0.0
//	--- FAIL: TestTheAnswerIsNotThirtyWaysOfSayingOneThing/the_selection_did_not_walk_away_from_relevance
//	    Error: []string{"agree-00.md", "differ-29.md", "differ-28.md", …} does not contain "differ-00.md"
//	    Messages: the most relevant of the differing documents is in the answer
//
// RE-DEMONSTRATED (2026-08-23 §5) under the expression, on the same corpus and with no
// assertion or fixture changed. At 1.0 both subtests fail, as above; at 0.0 the second
// does, and the row list in its message is the inversion the message names — the least
// relevant of the differing documents offered first.
func TestTheAnswerIsNotThirtyWaysOfSayingOneThing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswerIsNotThirtyWaysOfSayingOneThing")()
	s := pinRedundancyCorpus(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", pinRedundantQuery, "content", 30, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")
	rows := pinRows(res)
	require.Len(t, rows, 30, "thirty seats, thirty rows")

	t.Run("the rows are not thirty ways of saying one thing", func(t *testing.T) {
		differing := 0
		for _, p := range rows {
			if strings.HasPrefix(p, "differ-") {
				differing++
			}
		}
		require.GreaterOrEqual(t, differing, 16,
			"the answer is thirty documents that agree with each other; the ranking "+
				"returned a page of one document")
	})

	t.Run("the selection did not walk away from relevance", func(t *testing.T) {
		require.Contains(t, rows, "differ-00.md",
			"the most relevant of the differing documents is in the answer")
		// And they are offered in relevance order: a selection driven by novelty alone
		// offers the LEAST relevant first, which is exactly the inversion of this.
		seen := -1
		for _, p := range rows {
			var j int
			if _, serr := fmt.Sscanf(p, "differ-%d.md", &j); serr != nil {
				continue
			}
			require.Greater(t, j, seen,
				"the differing documents are offered most-relevant first; %s came after differ-%02d.md", p, seen)
			seen = j
		}
	})

	// The fixture's own claim, measured rather than asserted: the documents that agree
	// sit in the band the lambda measurement found the decisions in, not at 0.999.
	a0, err := vector.New(pinAgreeingVec(0))
	require.NoError(t, err)
	a1, err := vector.New(pinAgreeingVec(1))
	require.NoError(t, err)
	cos, cerr := vector.Cosine(a0, a1)
	require.NoError(t, cerr)
	require.InDelta(t, 0.90, cos, 1e-9,
		"the agreeing thirty are near-copies at 0.90, inside the 0.86-0.94 band the "+
			"2026-08-22 measurement found every real decision in")
}

// ---------------------------------------------------------------------------
// §1b — fusion
// ---------------------------------------------------------------------------

const pinFusionQuery = "beacon harbour"

// pinFusionMeaningQuery embeds to the SAME vector as pinFusionQuery and shares no word
// with any document, so asking it through the door is asking the meaning half alone:
// the term retrieval finds nothing, RRF(∅, X) = X, and the rows are that half's own order.
// That is how the half's ranking is obtained here — through the door, not by calling RRF.
const pinFusionMeaningQuery = "azimuthal quiescence"

// TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer is §1b, and it replaces
// TestRRFFusesBothHalvesInTheProductionPath.
//
// The one it replaces drove ToCvec over a fixture whose two halves held the same six
// documents in two orders, and asserted the fused order was neither. It could not fail on
// a fusion that dropped a half's exclusive material, because there was none.
//
// Here each half has a document the other never retrieves, and both are in the rows:
//
//	only-terms.md    the query's words are in it; it has no stored vector, so the meaning
//	                 half never returns it. It reaches the rows through the term half.
//	only-meaning.md  none of the query's words is in it; the term half never returns it.
//	                 It reaches the rows through the meaning half.
//
// BREAK AND RESTORE (2026-08-22 §1b): with C.RRF returning the receiver — `return c, nil`,
// the meaning half's own order — the term half's exclusive document is not in the answer:
//
//	--- FAIL: TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer
//	    Error: []string{"only-meaning.md","both-a.md","both-b.md","both-c.md"} does not
//	           contain "only-terms.md"
//	    Messages: the term half's own first document reaches the rows
func TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer")()
	const dims = 6
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	qv := pinConeVec(dims, 1, 1)
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{
		pinFusionQuery: qv, pinFusionMeaningQuery: qv,
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	write := func(path, body string) {
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)
	}
	index := func(path string, c float64, axis int) {
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0,
				document.Span{StartLine: 0, EndLine: 1}, pinConeVec(dims, axis, c))}))
	}
	// The query's two words, never adjacent, so the substring walk finds nothing and
	// every row here is a RANKED row.
	write("only-terms.md", "beacon after beacon after beacon, and the harbour, harbour, harbour")
	write("both-a.md", "the beacon stands over the harbour and is lit at dusk")
	write("both-b.md", "a beacon somewhere, and a harbour somewhere else, with much other text besides")
	write("both-c.md", "beacon once, harbour once, and then a great deal of unrelated material to dilute both")
	write("only-meaning.md", "the light above the anchorage is kindled each evening")
	// only-terms.md is deliberately NOT indexed: no stored vector, so the meaning half
	// cannot return it.
	index("both-a.md", 0.90, 2)
	index("both-b.md", 0.80, 3)
	index("both-c.md", 0.70, 4)
	index("only-meaning.md", 0.98, 5)
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	fused, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinFusionQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, fused.Degraded)
	rows := pinRows(fused)

	// The meaning half's own order, through the door: the same vector, asked with words
	// no document contains.
	meaningOnly, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinFusionMeaningQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, meaningOnly.Degraded)
	meaning := pinRows(meaningOnly)

	// The term half's own order, through the door: the same words, asked of a store whose
	// embedder can no longer answer — which is a whole derivation (ToClex) and what the
	// door runs when a question cannot embed.
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: &scriptedEmbedder{dims: dims}, Model: "test-model", Dimensions: dims})
	termOnly, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinFusionQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.True(t, termOnly.Degraded, "the question could not embed, so this is the term derivation")
	terms := pinRows(termOnly)

	require.NotContains(t, meaning, "only-terms.md", "the meaning half never retrieves it")
	require.NotContains(t, terms, "only-meaning.md", "the term half never retrieves it")

	require.Contains(t, rows, "only-terms.md", "the term half's own first document reaches the rows")
	require.Contains(t, rows, "only-meaning.md", "and so does the meaning half's")
	require.NotEqual(t, meaning, rows, "the rows are not the meaning half's own order")
	require.NotEqual(t, terms, rows, "nor the term half's")

	// And it is the fusion's arithmetic and not a concatenation: a document BOTH halves
	// rank outranks one that only a single half ranked, even where that one was its own
	// half's first. Neither half's order says that; the sum of two reciprocal ranks does.
	at := func(p string) int {
		for i, r := range rows {
			if r == p {
				return i
			}
		}
		return -1
	}
	require.Equal(t, 0, at("both-a.md"),
		"ranked by both halves, so its two reciprocal ranks sum above either half's exclusive first")
	require.Less(t, at("both-b.md"), at("only-terms.md"))
	require.Less(t, at("both-b.md"), at("only-meaning.md"))
}

// ---------------------------------------------------------------------------
// §1c — reranking
// ---------------------------------------------------------------------------

// TestTheJudgesChoiceIsRaisedBehindPlaceOne (was TestTheJudgesChoiceOpensTheAnswer) is §1c, and it replaces
// TestRerankJudgeIsAbsentByDefaultAndIsTheLastStage.
//
// The one it replaces was already at R, and this keeps everything it asserted — absent by
// default, the empty rerank_url installing no judge, a refusal keeping the caller's order.
// What it adds is the case the directive names: the judge's own pick, taken from the
// BOTTOM of the retrieval order, moving. A reversal (which is what the old pin used) is
// satisfied by any stage that permutes; a raise from last to second is not.
//
// CHANGED 2026-10-19 (directives/2026-10-19-decision-model-to-main.md): the stage no longer
// replaces retrieval's order, it adds a bonus for each place the judge raised a candidate,
// and the bonus cannot carry a candidate past place one (pkg/search, byBonus). The pick
// therefore lands SECOND and retrieval's first stays first; it used to open the answer.
//
// BREAK AND RESTORE (2026-08-22 §1c): with the rerank stage dropped from Q.ToCvec — the
// fused set returned unjudged, which is what shipped before the seam had a caller —
//
//	--- FAIL: TestTheJudgesChoiceOpensTheAnswer/the_judges_pick_opens_the_answer
//	    Error: Not equal: expected: "d7.md" actual: "d0.md"
//	    Messages: the judge scored the retrieval's LAST document highest, so the answer
//	              opens with it
func TestTheJudgesChoiceIsRaisedBehindPlaceOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgesChoiceIsRaisedBehindPlaceOne")()
	const dims, docs = 10, 8
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{
		pinRedundantQuery: pinConeVec(dims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < docs; i++ {
		p := fmt.Sprintf("d%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", p, fmt.Sprintf("passage number %d, wholly its own", i), nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(dims, 2+i, 0.95-0.05*float64(i)))}))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	require.Nil(t, s.rerankJudge(), "absent by default")
	plain, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
	require.NoError(t, err)
	retrieval := pinRows(plain)
	require.Equal(t, []string{"d0.md", "d1.md", "d2.md", "d3.md", "d4.md", "d5.md", "d6.md", "d7.md"},
		retrieval, "with no judge the rows are the retrieval's own order")

	last := retrieval[len(retrieval)-1]
	t.Run("the judge's pick is raised to just behind place one", func(t *testing.T) {
		// A judge that scores one passage — the retrieval's LAST — above everything
		// else, and is indifferent between the rest.
		s.SetRerankJudge(search.Sending(judgeFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
			out := make([]float64, len(passages))
			out[len(passages)-1] = 1
			return out, nil
		})))
		judged, jerr := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, jerr)
		rows := pinRows(judged)
		require.Equal(t, retrieval[0], rows[0],
			"the judge adds to retrieval's order and cannot unseat the document retrieval put first")
		require.Equal(t, last, rows[1],
			"the judge scored the retrieval's LAST document highest, so it is raised as far as the stage allows")
		require.ElementsMatch(t, retrieval, rows, "and nothing was dropped to make room")
	})

	t.Run("an empty rerank_url is no judge, not a broken one", func(t *testing.T) {
		s.SetRerankJudge(nil)
		require.Nil(t, s.rerankJudge())
		res, rerr := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, rerr)
		require.Equal(t, retrieval, pinRows(res))
	})

	t.Run("a judge that refuses keeps the caller's order", func(t *testing.T) {
		s.SetRerankJudge(search.Sending(judgeFunc(func(context.Context, string, []string) ([]float64, error) {
			return nil, errPinJudge
		})))
		res, rerr := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, rerr)
		require.Equal(t, retrieval, pinRows(res), "the search neither fails nor empties")
	})
}

// errPinJudge is a judge that will not answer. What it IS does not matter — every refusal
// takes the same path — so the fixture states one rather than borrowing a package's.
var errPinJudge = fmt.Errorf("the fixture's judge refuses")
