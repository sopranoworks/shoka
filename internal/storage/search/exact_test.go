package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// phraseFound is what a substring walk hands the gate: a document, the line the words
// are on, and the words in their context.
func phraseFound(t *testing.T, path string, line int, text string) Retrieved {
	t.Helper()
	at, err := document.NewChunk(document.NewFileRef(path), document.Part{}, line, text)
	require.NoError(t, err)
	return Retrieved{At: at, Score: 1}
}

// TestToCexactSeatsFarMoreThanAHalfAndStillStops. Two numbers, and neither is infinity.
//
// A ranked half's seats bound a POOL — the evidence a fusion needs — and the substring
// derivation's bound an ANSWER, because every candidate it holds reaches the caller as a
// match and the caller's `limit` is contractually forbidden from bounding it
// (docs/contracts/mcp-v1.md#clause-search-limit). So one is far larger than the other, and both are
// finite: a walk that found more documents than there are seats stops at the seats.
func TestToCexactSeatsFarMoreThanAHalfAndStillStops(t *testing.T) {
	corpus := &testCorpus{name: "walk"}
	for i := 0; i < PhraseSeats+50; i++ {
		corpus.phrase = append(corpus.phrase,
			phraseFound(t, fmt.Sprintf("doc%05d.md", i), i, "the words"))
	}

	q := askOf(t, corpus, "the words", 0)
	require.Greater(t, PhraseSeats, additions(0),
		"the answer's substring half seats far more than the ranked halves hand on")

	c, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, PhraseSeats, c.Len(), "and it stops there; no set is unbounded")
}

// TestEverySetThatBoundsAnAnswerRefusesPastItsNumber walks the sets a search opens whose
// number bounds an ANSWER and requires each to refuse past it.
//
// It was TestNoSetIsOpenedUnbounded, and the rename is the expression's doing rather than
// a weakening: under
//
//	C = Truncate(RRF(Truncate(MMR(Cvec), limit), Truncate(MMR(Clex), limit)), limit)
//
// the two ranked halves inside the fusion ARE opened unbounded, deliberately — MMR's
// input is the retrieval and what bounds a half is the cut that follows it. Neither of
// those sets is reachable from here: ToClex called on its own is the DEGRADE, where the
// set is the answer and holds what the answer offers.
//
// What the property was for is unchanged and is what the assertions still say: what a
// search SHOWS is a function of the caller's number and never of the corpus.
func TestEverySetThatBoundsAnAnswerRefusesPastItsNumber(t *testing.T) {
	corpus := &testCorpus{name: "everything"}
	for i := 0; i < additions(0)+20; i++ {
		corpus.terms = append(corpus.terms, atNoVector(fmt.Sprintf("t%05d.md", i), float64(1000-i)))
	}
	for i := 0; i < PhraseSeats+20; i++ {
		corpus.phrase = append(corpus.phrase, phraseFound(t, fmt.Sprintf("p%05d.md", i), i, "words"))
	}
	q := askOf(t, corpus, "words", 0)

	lex, err := q.ToClex()
	require.NoError(t, err)
	require.Equal(t, additions(0)+20, lex.Len(),
		"the ranked half holds what the retrieval reached: `limit` is applied by the "+
			"answer (C.arranged), which reaches past it on purpose")

	exact, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, PhraseSeats, exact.Len(), "the substring half stops at the answer's bound")

	held, err := lex.Then(exact)
	require.NoError(t, err)
	require.Equal(t, lex.Len()+PhraseSeats, held.Len(),
		"the merge refuses nothing either side held, and is itself bounded")
	require.Equal(t, PhraseSeats+lex.Len(), lex.answerSeats(),
		"and the number it is bounded by is the sum of what its sides could bring")
}

// TestAPhraseCandidateCarriesTheWordsAtItsPosition. The walk had the document open —
// that is how it decided it matched — so the words travel with the position and nothing
// re-opens anything to show them.
func TestAPhraseCandidateCarriesTheWordsAtItsPosition(t *testing.T) {
	corpus := &testCorpus{name: "walk", phrase: []Retrieved{
		phraseFound(t, "a.md", 7, "…the beacon was rebuilt…"),
	}}
	c, err := askOf(t, corpus, "beacon", 0).ToCexact()
	require.NoError(t, err)

	var seen int
	for cd := range c.All() {
		seen++
		require.Equal(t, 7, cd.Chunk().Span().StartLine)
		require.Equal(t, "…the beacon was rebuilt…", cd.Chunk().Text())
		require.False(t, cd.Chunk().Resolved(), "the walk knows no partition")
	}
	require.Equal(t, 1, seen)
}

// TestThenIsTheGatesOwnMerge. The answer is one set: the ranking, then what only the
// walk found. There is no path-keyed join anywhere in it — the gate's duplicate rule IS
// the merge — and what comes back is bounded by nothing, because one of its two sides
// is not.
func TestThenIsTheGatesOwnMerge(t *testing.T) {
	corpus := &testCorpus{
		name:  "both",
		terms: []Retrieved{atNoVector("ranked.md", 3), atNoVector("shared.md", 2)},
		phrase: []Retrieved{
			phraseFound(t, "shared.md", 1, "shared"),
			phraseFound(t, "walked.md", 4, "walked"),
		},
	}
	q := askOf(t, corpus, "a question", 0)

	ranked, err := q.ToClex()
	require.NoError(t, err)
	exact, err := q.ToCexact()
	require.NoError(t, err)

	held, err := ranked.Then(exact)
	require.NoError(t, err)
	require.Equal(t, []string{"ranked.md", "shared.md", "walked.md"}, held.Keys(),
		"the ranking's order first, then what only the walk found; each document once")

	// The receiver's candidate wins for a document both sides hold — the ranking's,
	// which is what makes the first ranked.Len() rows the ranking.
	for cd := range held.All() {
		if cd.Key() == "shared.md" {
			require.Equal(t, 2.0, cd.Evaluation(), "the ranking's own evaluation survives")
		}
	}

	// Neither side is changed by being combined.
	require.Equal(t, []string{"ranked.md", "shared.md"}, ranked.Keys())
	require.Equal(t, []string{"shared.md", "walked.md"}, exact.Keys())

	// And two fields still never meet.
	other, err := askOf(t, &testCorpus{name: "elsewhere"}, "a question", 0).ToClex()
	require.NoError(t, err)
	_, err = held.Then(other)
	require.ErrorIs(t, err, ErrDifferentField)
}

// TestTheTermStreamIsPulledToExhaustionAndStillSeatsTheSeats is what selecting by SCORE
// costs and what it does not.
//
// It costs the early stop: a set that keeps the BEST it is offered cannot stop pulling,
// because a document that loses to the current worst says nothing about the next one. So
// the stream is pulled once per document the retrieval can reach.
//
// What it does not cost is what is HELD, and what is READ. The set holds what the answer
// offers, and Locate — the read a document costs — runs once per HELD candidate and not
// once per offered one. That is the split the whole shape exists for, and this measures
// both halves of it against a retrieval offering ten times as many documents.
func TestTheTermStreamIsPulledToExhaustionAndStillSeatsTheSeats(t *testing.T) {
	corpus := &testCorpus{name: "wide"}
	offered := additions(0) * 10
	for i := 0; i < offered; i++ {
		corpus.terms = append(corpus.terms, atNoVector(fmt.Sprintf("t%05d.md", i), float64(1000-i)))
	}
	q := askOf(t, corpus, "words", 0)

	c, err := q.ToClex()
	require.NoError(t, err)
	require.Equal(t, offered, c.Len(),
		"the half holds what the retrieval reached; the caller's number is the ANSWER's")
	require.Equal(t, offered, corpus.termsPulled,
		"a keepBest set cannot stop early: every document offered is scored against the worst held")
	require.Equal(t, additions(0), corpus.locateCalls,
		"but the READ is one per row the answer offers, never one per document offered")
}

// TestTheSubstringWalkIsNeverPulledPastTheSeats is the property that DOES still hold
// where the retrieval's order is already the answer's: the phrase walk's instrument has
// one value on it, so walk order is the only order there is, the set keeps arrivals, and
// the walk is abandoned the moment they run out.
func TestTheSubstringWalkIsNeverPulledPastTheSeats(t *testing.T) {
	corpus := &testCorpus{name: "wide-walk"}
	pulled := 0
	for i := 0; i < PhraseSeats+50; i++ {
		corpus.phrase = append(corpus.phrase, atNoVector(fmt.Sprintf("p%05d.md", i), 1))
	}
	corpus.phrasePulled = &pulled
	q := askOf(t, corpus, "words", 0)

	c, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, PhraseSeats, c.Len())
	require.Equal(t, PhraseSeats+1, pulled,
		"the walk is pulled once per seat, plus the one that finds them full")
	require.True(t, c.Cut(), "and the answer knows it stopped rather than ended")
}

// TestTheMeaningStreamIsPulledToExhaustionAndTheFusionIsCutToTheLimit is what the
// expression does to the retrieval whose order has to be computed rather than stored.
//
// It was TestTheMeaningStreamIsNotPulledPastTheWindow, and it asserted 2×seats+1 pulls —
// the window, twice a pool that was itself three times the caller's number. Under
//
//	C = Truncate(RRF(Truncate(MMR(Cvec), limit), Truncate(MMR(Clex), limit)), limit)
//
// the truncation is written OUTSIDE the selection, so MMR's input is `Cvec` — the
// retrieval — and there is no width in front of it to stop at. The stream is therefore
// pulled to exhaustion, and what leaves is `limit`.
//
// The two numbers are still the point, and they are further apart than they were: forty
// documents are considered and ten are handed on. What makes that affordable is where the
// READ is — the words are not taken here any more (projectCorpus.Meanings) and not taken
// for a candidate until after the last cut (C.located), so a pull costs the record and
// not the file.
func TestTheMeaningStreamIsPulledToExhaustionAndTheFusionIsCutToTheLimit(t *testing.T) {
	corpus := &testCorpus{name: "meanings", vec: mustVec(unit(1, 0))}
	offered := additions(0) * 4
	for i := 0; i < offered; i++ {
		corpus.meanings = append(corpus.meanings, chunkWithVec(fmt.Sprintf("m%05d.md", i), 0, unit(1, 0)))
	}
	q := askOf(t, corpus, "words", 0)

	c, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	require.Equal(t, offered, c.Len(),
		"the fused set is the one half that had anything, whole: MMR SELECTED "+
			"DefaultAdditions of it and the rest rank behind the selection")
	require.Equal(t, offered, corpus.meaningsPulled,
		"MMR's input is the retrieval, so the cosine stream is pulled to exhaustion")
}
