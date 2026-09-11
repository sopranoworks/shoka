package search

import (
	"context"
	"iter"
	"slices"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// The ordering, in the package that holds it — and it is now the only one.
//
// This test lived in internal/storage while OrderHybrid and orderByRanking both did, and
// its subject was the two of them agreeing. OrderHybrid went with the last caller that
// needed it (the librarian adapter's own merge of two halves), so what is left is the
// live ordering alone and the two things the deleted one used to pin beside it.

// axis returns a unit vector along one axis, so every path in these tests has a
// distinct, valid vector and nothing is rejected for a reason the test is not about.
func axis(dims, i int) []float64 {
	v := make([]float64, dims)
	v[i] = 1
	return v
}

func f64(v float64) *float64 { return &v }

// TestTheOrderIsTheRankingsOwnOutput is what the old equivalence assertion became, twice
// reduced.
//
// It first compared two IMPLEMENTATIONS of reciprocal-rank fusion — the candidate fusion
// and storage's own fuseRRF over path lists — because a damping constant or a tie-break
// drifting apart in one of them would have made the live path and the degraded path order
// the same evidence differently. One implementation survived, so that comparison went.
//
// It then compared two ORDERINGS: OrderHybrid, which derived two rankings from a merged
// set's score COLUMNS, against orderByRanking, which orders by the halves' own fused
// output. One ordering survives — the merged set that needed the other one is gone — so
// what this holds now is the surviving one's own promise: rows walked in the ranking's
// order come out in the ranking's order, whatever their score columns say, including a
// pair that ties on the fused score and an entry ranked by one axis only.
//
// The fixture is deliberately awkward for exactly that reason.
func TestTheOrderIsTheRankingsOwnOutput(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOrderIsTheRankingsOwnOutput")()
	// The fixture is places and not rows because the ordering's subject is the
	// CANDIDATE: it runs before any row is made, over every candidate the set holds.
	// What each entry says is now only that SOMETHING measured a number for it — the
	// ordering compares positions and names, so there is no score left for a place to
	// carry and no column for a fixture to state.
	merged := []place{
		{key: "both-high.md", scored: true},
		{key: "sem-only.md", scored: true},
		{key: "lex-only.md", scored: true},
		{key: "both-low.md", scored: true},
		{key: "sem-mid.md", scored: true},
		{key: "lex-mid.md", scored: true},
	}

	// The two per-axis rankings, written out rather than derived from the rows. They
	// are what each retrieval would have HANDED BACK, and deriving them from the score
	// columns is precisely the move the deleted ordering made — reading them off the
	// rows here would smuggle it back into the test.
	simOrder := []string{"sem-only.md", "both-high.md", "sem-mid.md", "both-low.md"}
	lexOrder := []string{"lex-only.md", "lex-mid.md", "both-high.md", "both-low.md"}

	const dims = 8
	idx := map[string]int{}
	for i, p := range merged {
		idx[p.key] = i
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
			part, perr := document.NewStoredChunk(document.NewFileRef(p), 0, document.Span{}, []document.Window{{Vec: ev}}, "", false)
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

	fused, err := sem.RRF(lex)
	require.NoError(t, err)
	want := fused.Keys()

	// The whole point: the places are put in the fused ranking's order because that is
	// how the answer is built — one walk over one set, the ranking first — and the
	// ordering reads the RANKED flag rather than joining anything back or re-reading a
	// score. A candidate's rank is its index, and one carrying a cosine no retrieval
	// ranked it for (an exact hit is scored with no floor) cannot borrow a position
	// on that axis, because no axis is consulted here at all.
	at := make(map[string]place, len(merged))
	for _, p := range merged {
		at[p.key] = p
	}
	ps := make([]place, 0, len(merged))
	for i, k := range want {
		p := at[k]
		p.ranked = i < fused.Len()
		ps = append(ps, p)
	}
	got := make([]string, 0, len(merged))
	for _, i := range orderByRanking(ps) {
		got = append(got, ps[i].key)
	}
	require.Equal(t, want, got)
}

// TestWithNoTermSignalTheOrderIsStillTheRankings is the case that used to be the
// exception, and it is one of §5's pins: the answer's rows are the ranking's order even
// when nothing carries a term score.
//
// It used to re-sort the scored tier by COSINE here, which discarded the fusion and the
// reranking both — measured on 2026-08-22, where a reranked [f e d c b a] reached the
// caller as [a b c d e f]. A search with no term signal is not a special case: it is a
// search whose fusion had one input, and RRF(∅, X) = X answers it without a branch. So
// the ranking arrives already MMR-selected and already judged, and this function's only
// job is not to undo that.
//
// The similarities below descend AGAINST the ranking on purpose. If a cosine comparator
// ever returns here, this fixture inverts and the test says so.
func TestWithNoTermSignalTheOrderIsStillTheRankings(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWithNoTermSignalTheOrderIsStillTheRankings")()
	// Every candidate is RANKED and none carries a term score: this is the one-axis
	// search, exactly as the vector half hands it over.
	ps := []place{
		{key: "c.md", ranked: true, scored: true},
		{key: "a.md", ranked: true, scored: true},
		{key: "nil.md", ranked: true},
		{key: "b.md", ranked: true, scored: true},
	}
	got := make([]string, 0, len(ps))
	for _, i := range orderByRanking(ps) {
		got = append(got, ps[i].key)
	}
	require.Equal(t, []string{"c.md", "a.md", "b.md", "nil.md"}, got,
		"the ranking's order, with the one candidate nothing measured last")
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
func (c *wiringCorpus) Terms(Q) (iter.Seq[Retrieved], Coverage) {
	return slices.Values(c.found), Coverage{}
}
func (c *wiringCorpus) Meanings(context.Context, Q) (iter.Seq[document.Chunk], error) {
	return func(func(document.Chunk) bool) {}, nil
}
func (c *wiringCorpus) Locate(_ Q, at document.Chunk) (document.Chunk, error) {
	return at, nil
}
func (c *wiringCorpus) Judge() Judge { return nil }

// What an answer would ask. This test's subject is the two ORDERINGS over rows a test
// wrote by hand, so nothing here is retrieved and nothing is remembered.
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

// TestTheAnswerIsTheSetsAndTakesNothing is §2's shape, held mechanically rather than by
// the signature alone: a set makes its own answer, from the field it belongs to, and a
// zero set — which belongs to no field — makes no answer at all rather than panicking on
// a corpus it does not have.
func TestTheAnswerIsTheSetsAndTakesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswerIsTheSetsAndTakesNothing")()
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
	require.Equal(t, Coverage{}, got.Terms,
		"this set ran no term retrieval, so it measured no coverage and claims none")
	// The coverage is the TERM retrieval's second reading, and it reaches the answer
	// ON THE SET — never by walking the rows, and never by asking the corpus a
	// question about the whole search after the fact.
	lex, err := q.ToClex()
	require.NoError(t, err)
	require.Equal(t, Coverage{Present: []string{"beacon"}, Known: true}, lex.MakeResult().Terms,
		"a set that pulled the term retrieval carries what it reported")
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

// TestAFullPoolIsNotACutAnswer is the line between FILLING seats and being OFFERED more
// than they hold, which is the line C.Then's mark is actually drawn on.
//
// A pool whose seats are exactly full has refused nobody: every candidate it was offered
// is in it, and nothing ranked outside it. That is the design working and it reaches no
// reader as `truncated`. Being offered a candidate there is no seat for is the other
// thing, and it means the same wherever the seats are — so the mark travels from a POOL
// as readily as from the walk.
//
// This test used to assert the opposite of that last sentence: it built a pool that HAD
// been offered more than it could hold and required the merged answer to report nothing,
// on the reasoning that "a ranked half's seats bound the POOL a fusion needs to see, and
// a pool filling is the design working". The reasoning conflated the two cases above, and
// the assertion was the shape of the defect the mark's route had. What is kept is the
// proposition the name states — a FULL pool is not a cut answer — now tested on a pool
// that is full rather than on one that overflowed.
func TestAFullPoolIsNotACutAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFullPoolIsNotACutAnswer")()
	corpus := &testCorpus{name: "cut"}
	q := askOf(t, corpus, "beacon", 0)

	// A ranked half whose seats are exactly full, offered nothing further.
	full := q.candidates(1, aPool)
	require.NoError(t, full.admit(namedChunk(t, "2026-01-01-a.md", 0, "a"), 1))
	require.False(t, full.Cut(), "filling the last seat refuses nobody")

	// An empty substring derivation, which stopped at nothing.
	walk := q.candidates(PhraseSeats, theAnswer)
	merged, err := full.Then(walk)
	require.NoError(t, err)
	require.False(t, merged.Cut(),
		"a full pool must not reach the answer as `truncated`")
	require.False(t, merged.MakeResult().Truncated)

	// The same walk, having stopped short: now the answer says so.
	stopped := q.candidates(1, theAnswer)
	require.NoError(t, stopped.admit(namedChunk(t, "2026-01-03-c.md", 0, "c"), 1))
	require.Error(t, stopped.admit(namedChunk(t, "2026-01-04-d.md", 0, "d"), 1))
	merged, err = full.Then(stopped)
	require.NoError(t, err)
	require.True(t, merged.Cut(), "the derivation that bounds the ANSWER stopped short")
	require.True(t, merged.MakeResult().Truncated)

	// And the case the old form denied: a pool that was OFFERED more than it holds.
	// A candidate ranked outside it and did not get a seat, so the answer says so —
	// with an empty walk beside it, so nothing else could have set the mark.
	overflowed := q.candidates(1, aPool)
	require.NoError(t, overflowed.admit(namedChunk(t, "2026-01-05-e.md", 0, "e"), 1))
	require.Error(t, overflowed.admit(namedChunk(t, "2026-01-06-f.md", 0, "f"), 1))
	require.True(t, overflowed.Cut(), "the pool was offered more than it holds, and says so")
	merged, err = overflowed.Then(q.candidates(PhraseSeats, theAnswer))
	require.NoError(t, err)
	require.True(t, merged.Cut(), "and the answer carries it, whatever the pool's seats bound")
	require.True(t, merged.MakeResult().Truncated)
}

// TestTheRankingIsTheAnswersLeadingPrefix pins what C.Then writes and what the ordering
// reads: the receiver's candidates come first, all of them, so a row's rank IS its index
// while that index is below the count — and nothing looks a path up in anything.
func TestTheRankingIsTheAnswersLeadingPrefix(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRankingIsTheAnswersLeadingPrefix")()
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
