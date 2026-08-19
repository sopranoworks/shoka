package search

import (
	"context"
	"iter"
	"slices"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// The two orderings, in the package that now holds both of them.
//
// This test lived in internal/storage while OrderHybrid and orderByRanking did. They
// moved here with the row type they order, and it followed: the subject is two ORDERINGS
// over one fusion, and neither of them is a store's business.

// axis returns a unit vector along one axis, so every path in these tests has a
// distinct, valid vector and nothing is rejected for a reason the test is not about.
func axis(dims, i int) []float64 {
	v := make([]float64, dims)
	v[i] = 1
	return v
}

func f64(v float64) *float64 { return &v }

// TestTheTwoOrderingsAgreeOnTheSameRankings is what the old equivalence assertion
// became.
//
// It used to compare two IMPLEMENTATIONS of reciprocal-rank fusion — ranking.RRF over
// candidate sets, and storage's own fuseRRF over path lists — because there were two,
// and a damping constant or a tie-break drifting apart in one of them would have made
// the live path and the degraded path order the same evidence differently. There is
// one implementation now (Candidates.rrf), so that comparison would be a thing
// asserted against itself, and it is gone.
//
// What is left is not tautological and is worth more: the two ORDERINGS still exist.
// OrderHybrid derives two rankings from a merged set's score columns; the live path
// orders by the halves' own fused output through orderByRanking. Those are different
// functions over different inputs, sharing only the fusion, and they must agree on the
// same evidence — otherwise a search and its degraded counterpart would disagree about
// what outranks what.
//
// The fixture is deliberately awkward: entries ranked by one axis only, entries ranked
// by both, and a pair that ties on the fused score so the path tie-break has to decide.
func TestTheTwoOrderingsAgreeOnTheSameRankings(t *testing.T) {
	merged := []Match{
		{Path: "both-high.md", Similarity: f64(0.90), Lexical: f64(3.0)},
		{Path: "sem-only.md", Similarity: f64(0.95)},
		{Path: "lex-only.md", Lexical: f64(9.0)},
		{Path: "both-low.md", Similarity: f64(0.10), Lexical: f64(0.5)},
		{Path: "sem-mid.md", Similarity: f64(0.50)},
		{Path: "lex-mid.md", Lexical: f64(4.0)},
	}

	simOrder := rankedPaths(merged, func(m Match) (float64, bool) {
		if m.Similarity == nil {
			return 0, false
		}
		return *m.Similarity, true
	})
	lexOrder := rankedPaths(merged, func(m Match) (float64, bool) {
		if m.Lexical == nil {
			return 0, false
		}
		return *m.Lexical, true
	})

	const dims = 8
	idx := map[string]int{}
	for i, m := range merged {
		idx[m.Path] = i
	}
	// The two rankings are built through the path's own gate, which is the only way a
	// candidate comes to exist: a question is raised of a corpus, and the retrievals'
	// findings are seated in their own order. The evaluation is not what ranks anything
	// here — RRF fuses by RANK, and the rank is the order these are seated in, which is
	// each retrieval's own.
	corpus := &wiringCorpus{}
	half := func(order []string) C {
		found := make([]Retrieved, 0, len(order))
		for _, p := range order {
			ev, verr := vector.New(axis(dims, idx[p]))
			require.NoError(t, verr)
			part, perr := document.NewStoredChunk(document.NewFileRef(p), 0, document.Span{}, ev, "")
			require.NoError(t, perr)
			found = append(found, Retrieved{At: part, Score: float64(len(order) - len(found))})
		}
		corpus.found = found
		q, err := Ask(corpus, "a question", "content", ModeHybrid, 0, "", "")
		require.NoError(t, err)
		c, err := q.ToClex()
		require.NoError(t, err)
		return c
	}
	sem, lex := half(simOrder), half(lexOrder)

	want := make([]string, 0, len(merged))
	for _, m := range OrderHybrid(merged) {
		want = append(want, m.Path)
	}
	fused, err := sem.RRF(lex)
	require.NoError(t, err)
	require.Equal(t, want, fused.Keys())

	// And the whole search path agrees: orderByRanking over rows in the fused
	// ranking's own order reproduces the order OrderHybrid derives from the score
	// columns. The rows are put in that order because that is how the answer is built
	// — one walk over one set, the ranking first — and the ordering reads the count
	// rather than joining anything back.
	rows := make([]Match, 0, len(merged))
	at := make(map[string]Match, len(merged))
	for _, m := range merged {
		at[m.Path] = m
	}
	for _, k := range fused.Keys() {
		rows = append(rows, at[k])
	}
	got := make([]string, 0, len(merged))
	for _, m := range orderByRanking(rows, fused.Len()) {
		got = append(got, m.Path)
	}
	require.Equal(t, want, got)
}

// wiringCorpus is a corpus that retrieves exactly what a test tells it to, so this
// test's subject is the two ORDERINGS and not a store. Both halves are raised of the
// SAME corpus value and the same phrase, which is what makes them one field — two
// fields' candidates never meet, and RRF is where that is decided.
type wiringCorpus struct{ found []Retrieved }

func (c *wiringCorpus) Open() (Identity, error) {
	return Identity{Namespace: "ns", Project: "wiring", Dir: "/wiring"}, nil
}
func (c *wiringCorpus) Phrase(Q) (iter.Seq[Retrieved], error) {
	return func(func(Retrieved) bool) {}, nil
}
func (c *wiringCorpus) Embedding(context.Context, Q) (*vector.EvaluationVector, error) {
	return nil, nil
}
func (c *wiringCorpus) Terms(Q) iter.Seq[Retrieved] { return slices.Values(c.found) }
func (c *wiringCorpus) Meanings(context.Context, Q) (iter.Seq[document.Chunk], error) {
	return func(func(document.Chunk) bool) {}, nil
}
func (c *wiringCorpus) Locate(_ Q, at document.Chunk) (document.Chunk, error) {
	return at, nil
}
func (c *wiringCorpus) Judge() Judge { return nil }

// What an answer would ask. This test's subject is the two ORDERINGS over rows a test
// wrote by hand, so nothing here is retrieved and nothing is remembered.
func (c *wiringCorpus) Coverage() Coverage                          { return Coverage{} }
func (c *wiringCorpus) RetrievedByTerms(string) (float64, bool)     { return 0, false }
func (c *wiringCorpus) RetrievedByMeaning(string) (Retrieved, bool) { return Retrieved{}, false }
func (c *wiringCorpus) RetrievedByPhrase(string) (Retrieved, bool)  { return Retrieved{}, false }
func (c *wiringCorpus) BestPart(Q, string) (Retrieved, bool)        { return Retrieved{}, false }
func (c *wiringCorpus) Compare(a, b *document.FileRef) int {
	ad, _ := a.Date()
	bd, _ := b.Date()
	if ad == bd {
		return 0
	}
	if ad > bd {
		return -1
	}
	return 1
}

// TestTheAnswerIsTheSetsAndTakesNothing holds the answer's shape mechanically rather than by
// the signature alone: a set makes its own answer, from the field it belongs to, and a
// zero set — which belongs to no field — makes no answer at all rather than panicking on
// a corpus it does not have.
func TestTheAnswerIsTheSetsAndTakesNothing(t *testing.T) {
	var zero C
	require.Equal(t, R{}, zero.MakeResult(),
		"a set with no field names no corpus, so there is nothing to ask and nothing to report")

	corpus := &testCorpus{
		name:     "answers",
		coverage: Coverage{Present: []string{"beacon"}, Known: true},
		byTerms:  map[string]float64{"2026-01-01-a.md": 2.5},
	}
	q := askOf(t, corpus, "beacon", 0)
	c := q.candidates(4, theAnswer)
	require.NoError(t, c.admit(namedChunk(t, "2026-01-01-a.md", 3, "the beacon"), 2.5))
	require.NoError(t, c.admit(namedChunk(t, "2026-01-02-b.md", 0, "nothing here"), 1.0))

	got := c.MakeResult()
	require.Equal(t, Coverage{Present: []string{"beacon"}, Known: true}, got.Terms,
		"the coverage comes from the field's corpus, not from a walk over the rows")
	require.Len(t, got.Matches, 2)
	require.Equal(t, "2026-01-01-a.md", got.Matches[0].Path)
	require.Equal(t, 3, got.Matches[0].Offset, "the row's position is the candidate's")
	require.Equal(t, "the beacon", got.Matches[0].Snippet, "and its words are the candidate's")
	require.NotNil(t, got.Matches[0].Lexical, "what the term instrument measured, asked of it")
	require.Equal(t, 2.5, *got.Matches[0].Lexical)
	require.Nil(t, got.Matches[1].Lexical,
		"absent is 'not measured', which is not a score of zero")
	require.Nil(t, got.Matches[0].Similarity, "no meaning retrieval ran, so no cosine is claimed")
}

// TestAFullPoolIsNotACutAnswer is the rule C.Then now applies, and the reason the door
// no longer picks which side's mark to report.
//
// A ranked half's seats bound the POOL a fusion needs to see, and a pool filling is the
// design working: reporting it as `truncated` would make the marker mean nothing, because
// every search of a corpus larger than thirty documents would carry it. The substring
// derivation's seats bound the ANSWER, and its filling is exactly what a reader must be
// told. The merged set inherits from the second and not from the first.
func TestAFullPoolIsNotACutAnswer(t *testing.T) {
	corpus := &testCorpus{name: "cut"}
	q := askOf(t, corpus, "beacon", 0)

	// A ranked half that was offered more than it could hold.
	pool := q.candidates(1, aPool)
	require.NoError(t, pool.admit(namedChunk(t, "2026-01-01-a.md", 0, "a"), 1))
	require.Error(t, pool.admit(namedChunk(t, "2026-01-02-b.md", 0, "b"), 1))
	require.True(t, pool.Cut(), "the pool was offered more than it holds, and says so")

	// An empty substring derivation, which stopped at nothing.
	walk := q.candidates(PhraseSeats, theAnswer)
	merged, err := pool.Then(walk)
	require.NoError(t, err)
	require.False(t, merged.Cut(),
		"a full pool must not reach the answer as `truncated`")
	require.False(t, merged.MakeResult().Truncated)

	// The same walk, having stopped short: now the answer says so.
	stopped := q.candidates(1, theAnswer)
	require.NoError(t, stopped.admit(namedChunk(t, "2026-01-03-c.md", 0, "c"), 1))
	require.Error(t, stopped.admit(namedChunk(t, "2026-01-04-d.md", 0, "d"), 1))
	merged, err = pool.Then(stopped)
	require.NoError(t, err)
	require.True(t, merged.Cut(), "the derivation that bounds the ANSWER stopped short")
	require.True(t, merged.MakeResult().Truncated)
}

// TestTheRankingIsTheAnswersLeadingPrefix pins what C.Then writes and what the ordering
// reads: the receiver's candidates come first, all of them, so a row's rank IS its index
// while that index is below the count — and nothing looks a path up in anything.
func TestTheRankingIsTheAnswersLeadingPrefix(t *testing.T) {
	corpus := &testCorpus{name: "prefix"}
	q := askOf(t, corpus, "beacon", 0)

	ranked := q.candidates(4, aPool)
	require.NoError(t, ranked.admit(namedChunk(t, "2026-01-01-r1.md", 0, "r1"), 9))
	require.NoError(t, ranked.admit(namedChunk(t, "2026-01-02-r2.md", 0, "r2"), 8))
	require.Equal(t, 2, ranked.rankedLen(), "a set this package opens IS a ranking, whole")

	walk := q.candidates(4, theAnswer)
	require.NoError(t, walk.admit(namedChunk(t, "2026-01-03-w1.md", 0, "w1"), 1))
	// A document BOTH sides hold is one candidate, and it is the RANKING's.
	require.NoError(t, walk.admit(namedChunk(t, "2026-01-01-r1.md", 0, "r1"), 1))

	merged, err := ranked.Then(walk)
	require.NoError(t, err)
	require.Equal(t, 3, merged.Len())
	require.Equal(t, 2, merged.rankedLen(),
		"the ranking is exactly the receiver's length; the duplicate did not extend it")
	require.Equal(t, []string{"2026-01-01-r1.md", "2026-01-02-r2.md", "2026-01-03-w1.md"},
		merged.Keys())
}

// namedChunk is a candidate's chunk, at a line, with words. The date in the name keeps
// the gate's tie-break away from the path comparison, which is not what these test.
func namedChunk(t *testing.T, path string, line int, text string) document.Chunk {
	t.Helper()
	at, err := document.NewChunk(document.NewFileRef(path), document.Part{}, line, text)
	require.NoError(t, err)
	return at
}
