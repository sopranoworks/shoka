package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// `truncated` means a candidate ranked outside and did not get a seat. Both ranked halves
// rank and seat — cosine ranks and seats, the term instrument ranks and seats — and in
// each the overflow is documents that did not make the cut. These pin that each half's
// overflow, ALONE, reaches R.
//
// # Why each is posed here rather than as a generated land
//
// Because through the door neither half can be made to overflow on its own while the
// answer's own limit removes nothing:
//
//   - the halves open at twice what the answer offers, so a half that overflows leaves the
//     fused set holding more than the limit's additions — the limit fires too, and the two
//     sources of the mark cannot be told apart. The one escape is the substring exemption
//     (a match the walk found is offered whatever the limit is), which is what the
//     libbench discriminating land uses;
//   - and with an offline term-frequency embedder a document's meaning proximity comes
//     from the query's OWN tokens, so a meaning hit is a term hit: the meaning half
//     cannot be offered more documents than the term half was. The term half's overflow
//     alone is therefore posable on a generated land (and is posed there); the meaning
//     half's alone is not.
//
// Here the two retrievals are independent by construction, so each half can be handed more
// than its seats while the other is handed nothing, and the walk keeps the limit out of the
// way. The path that runs is the real one — Q.ToCvec, then C.Then, then C.MakeResult.

// overflowFixture is one land for these pins: `meaningsOffered` chunks for the meaning
// half, `termsOffered` entries for the term half, and every document also found by the
// substring walk so the answer's own limit removes nothing.
//
// The documents are disjoint between the halves, so which half was offered what is not a
// question — it is the fixture's shape.
type overflowFixture struct {
	corpus *testCorpus
	q      Q
	limit  int
	seats  int
	walked int
}

func overflowLand(t *testing.T, limit, meaningsOffered, termsOffered int) overflowFixture {
	t.Helper()
	corpus := &testCorpus{
		name:      "overflow",
		vec:       mustVec(unit(1, 0, 0)),
		byTerms:   map[string]float64{},
		byMeaning: map[string]Retrieved{},
		byPhrase:  map[string]Retrieved{},
	}
	// The meaning half's documents: descending cosine, so the retrieval hands them back
	// best first the way the real one does.
	for i := 0; i < meaningsOffered; i++ {
		path := fmt.Sprintf("meaning/2026-01-%02d-m.md", i+1)
		// A vector whose cosine against the question's axis falls with i, and which
		// stays well clear of 1 so nothing here is a degenerate duplicate.
		ch := chunkWithVec(path, 0, unit(1, float64(i+1)/10, 0))
		corpus.meanings = append(corpus.meanings, ch)
		corpus.byMeaning[path] = Retrieved{At: ch, Score: 1 - float64(i)/100}
	}
	// The term half's documents: descending BM25, disjoint from the meaning half's.
	for i := 0; i < termsOffered; i++ {
		path := fmt.Sprintf("term/2026-02-%02d-t.md", i+1)
		ch := chunkWithVec(path, 0, unit(0, 1, float64(i+1)/10))
		corpus.terms = append(corpus.terms, Retrieved{At: ch, Score: float64(termsOffered - i)})
		corpus.byTerms[path] = float64(termsOffered - i)
	}
	// And the walk finds every one of them, so every row is exempt from the limit.
	for _, r := range corpus.terms {
		corpus.phrase = append(corpus.phrase, r)
		corpus.byPhrase[r.At.Key()] = r
	}
	for _, ch := range corpus.meanings {
		r := Retrieved{At: ch, Score: 0}
		corpus.phrase = append(corpus.phrase, r)
		corpus.byPhrase[ch.Key()] = r
	}
	return overflowFixture{
		corpus: corpus,
		q:      askOf(t, corpus, "beacon", limit),
		limit:  limit,
		seats:  2 * additions(limit),
		walked: meaningsOffered + termsOffered,
	}
}

// answer runs the path the door runs and hands back what a reader gets.
func (f overflowFixture) answer(t *testing.T) R {
	t.Helper()
	ranked, _, err := f.q.ToCvec(context.Background())
	require.NoError(t, err)
	exact, err := f.q.ToCexact()
	require.NoError(t, err)
	held, err := ranked.Then(exact)
	require.NoError(t, err)
	return held.MakeResult()
}

// verify is what §3 asks of every land, done before any mark is read: the property is
// stated, measured on what the question retrieves, and quoted. What is measured here is
// how many candidates each half was OFFERED — the retrievals count their own pulls — and
// how many seats each opened.
func (f overflowFixture) verify(t *testing.T, res R, which string) {
	t.Helper()
	offeredMeanings := f.corpus.meaningsPulled
	offeredTerms := f.corpus.termsPulled
	exempt := 0
	for _, m := range res.Matches {
		if m.Match == "exact" || m.Match == "both" {
			exempt++
		}
	}
	additionsHeld := len(res.Matches) - exempt
	t.Logf("%s: limit=%d, each half opens %d seats; the meaning half was offered %d, the term half %d; "+
		"the walk found %d (ceiling %d, never reached); %d rows, %d of them substring matches, %d additions",
		which, f.limit, f.seats, offeredMeanings, offeredTerms,
		f.walked, PhraseSeats, len(res.Matches), exempt, additionsHeld)
	require.Equal(t, len(res.Matches), exempt,
		"every row is a substring match, so the answer's own limit removes nothing")
	require.LessOrEqual(t, additionsHeld, f.limit,
		"and the limit is not reached: %d additions, limit %d", additionsHeld, f.limit)
	require.Less(t, f.walked, PhraseSeats, "the walk's own ceiling never bit")
}

// TestTheMeaningHalfsOverflowReachesTheAnswer: the cosine ranking is offered more
// documents than it has seats and the term ranking is offered none. Nothing else in the
// path drops anything. The answer says it stopped.
func TestTheMeaningHalfsOverflowReachesTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheMeaningHalfsOverflowReachesTheAnswer")()
	const limit = 2
	f := overflowLand(t, limit, 2*additions(limit)+1, 0)
	res := f.answer(t)
	f.verify(t, res, "meaning half overflows, term half offered nothing")

	require.Greater(t, f.corpus.meaningsPulled, f.seats,
		"the meaning half was offered more than it holds: %d offered, %d seats",
		f.corpus.meaningsPulled, f.seats)
	require.Zero(t, f.corpus.termsPulled, "and the term half was offered nothing, so it refused nobody")

	require.True(t, res.Truncated,
		"a candidate ranked outside the cosine half and did not get a seat, and that reaches R")
}

// TestTheTermHalfsOverflowReachesTheAnswer is the same statement for the other half: the
// term ranking is offered more than it has seats, the cosine ranking is offered none.
func TestTheTermHalfsOverflowReachesTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTermHalfsOverflowReachesTheAnswer")()
	const limit = 2
	f := overflowLand(t, limit, 0, 2*additions(limit)+1)
	res := f.answer(t)
	f.verify(t, res, "term half overflows, meaning half offered nothing")

	require.Greater(t, f.corpus.termsPulled, f.seats,
		"the term half was offered more than it holds: %d offered, %d seats",
		f.corpus.termsPulled, f.seats)
	require.Zero(t, f.corpus.meaningsPulled, "and the meaning half was offered nothing, so it refused nobody")

	require.True(t, res.Truncated,
		"a candidate ranked outside the term half and did not get a seat, and that reaches R")
}

// TestNeitherHalfOverflowedAndNothingWasRemovedIsNoMark is the complement, and it is what
// keeps the mark worth reading: both halves offered fewer documents than they have seats,
// the walk stopping at nothing, the limit removing nothing. The answer holds every match
// there is and says nothing.
func TestNeitherHalfOverflowedAndNothingWasRemovedIsNoMark(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNeitherHalfOverflowedAndNothingWasRemovedIsNoMark")()
	const limit = 2
	seats := 2 * additions(limit)
	f := overflowLand(t, limit, seats-1, seats-1)
	res := f.answer(t)
	f.verify(t, res, "neither half overflows")

	require.LessOrEqual(t, f.corpus.meaningsPulled, f.seats,
		"the meaning half held everything it was offered: %d offered, %d seats",
		f.corpus.meaningsPulled, f.seats)
	require.LessOrEqual(t, f.corpus.termsPulled, f.seats,
		"and so did the term half: %d offered, %d seats", f.corpus.termsPulled, f.seats)

	require.False(t, res.Truncated,
		"nothing ranked outside anything and nothing was removed, so there is nothing to say")
}

// TestExactlyFullSeatsAreNotAnOverflow is the line the mark is drawn on, at R: a half
// offered EXACTLY its seats refused nobody, and an answer made of two such halves says
// nothing. Filling is not overflowing — the gate writes its mark on the arrival that finds
// the seats taken, not on the last one that fits.
func TestExactlyFullSeatsAreNotAnOverflow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactlyFullSeatsAreNotAnOverflow")()
	const limit = 2
	seats := 2 * additions(limit)
	f := overflowLand(t, limit, seats, seats)
	res := f.answer(t)
	f.verify(t, res, "both halves exactly full")

	require.Equal(t, f.seats, f.corpus.meaningsPulled, "the meaning half's seats are exactly full")
	require.Equal(t, f.seats, f.corpus.termsPulled, "and so are the term half's")

	require.False(t, res.Truncated, "a full half is not an overflowing half")
}
