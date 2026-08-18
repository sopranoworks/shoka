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
// (docs/contracts/mcp-v1.md:484-485). So one is far larger than the other, and both are
// finite: a walk that found more documents than there are seats stops at the seats.
func TestToCexactSeatsFarMoreThanAHalfAndStillStops(t *testing.T) {
	corpus := &testCorpus{name: "walk"}
	for i := 0; i < PhraseSeats+50; i++ {
		corpus.phrase = append(corpus.phrase,
			phraseFound(t, fmt.Sprintf("doc%05d.md", i), i, "the words"))
	}

	q := askOf(t, corpus, "the words", 0)
	require.Equal(t, candidateSeats, q.Seats(), "the ranked derivations' pool")
	require.Greater(t, PhraseSeats, candidateSeats, "the answer's half seats far more")

	c, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, PhraseSeats, c.Len(), "and it stops there; no set is unbounded")
}

// TestNoSetIsOpenedUnbounded walks every set a search opens and requires each to refuse
// past its own number. It is the property the seats exist for: what a search holds is a
// function of the seats and never of the corpus.
func TestNoSetIsOpenedUnbounded(t *testing.T) {
	corpus := &testCorpus{name: "everything"}
	for i := 0; i < candidateSeats+20; i++ {
		corpus.terms = append(corpus.terms, atNoVector(fmt.Sprintf("t%05d.md", i), float64(1000-i)))
	}
	for i := 0; i < PhraseSeats+20; i++ {
		corpus.phrase = append(corpus.phrase, phraseFound(t, fmt.Sprintf("p%05d.md", i), i, "words"))
	}
	q := askOf(t, corpus, "words", 0)

	lex, err := q.ToClex()
	require.NoError(t, err)
	require.Equal(t, candidateSeats, lex.Len(), "the ranked half stops at its pool")

	exact, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, PhraseSeats, exact.Len(), "the substring half stops at the answer's bound")

	held, err := lex.Then(exact)
	require.NoError(t, err)
	require.Equal(t, candidateSeats+PhraseSeats, held.Len(),
		"the merge refuses nothing either side held, and is itself bounded")
	require.Equal(t, answerSeats, held.q.candidates(answerSeats).seats,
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

// TestARetrievalIsNeverPulledPastTheSeats is the bounded-pull property at this seam: the source
// streams, the sink counts, and what the source is asked for is what the sink had room
// for. A retrieval that offered ten times the seats is pulled exactly seats+1 times —
// the one extra being the candidate the gate refuses, which is how the derivation learns
// the seats are full.
func TestARetrievalIsNeverPulledPastTheSeats(t *testing.T) {
	corpus := &testCorpus{name: "wide"}
	for i := 0; i < candidateSeats*10; i++ {
		corpus.terms = append(corpus.terms, atNoVector(fmt.Sprintf("t%05d.md", i), float64(1000-i)))
	}
	q := askOf(t, corpus, "words", 0)

	c, err := q.ToClex()
	require.NoError(t, err)
	require.Equal(t, candidateSeats, c.Len())
	require.Equal(t, candidateSeats+1, corpus.termsPulled,
		"the stream is pulled once per seat, plus the one that finds them full")

	// And the source was never told the number. It reads Q.Seats only because this
	// fixture records what it saw; production sources read nothing.
	require.Equal(t, candidateSeats, corpus.seatsSeen,
		"the fixture observes the field's number; nothing in it acts on it")
}

// TestTheMeaningStreamIsNotPulledPastTheSeats is the same property for the retrieval
// whose order has to be computed rather than stored.
func TestTheMeaningStreamIsNotPulledPastTheSeats(t *testing.T) {
	corpus := &testCorpus{name: "meanings", vec: mustVec(unit(1, 0))}
	for i := 0; i < candidateSeats*4; i++ {
		corpus.meanings = append(corpus.meanings, chunkWithVec(fmt.Sprintf("m%05d.md", i), 0, unit(1, 0)))
	}
	q := askOf(t, corpus, "words", 0)

	c, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	require.Equal(t, candidateSeats, c.Len(), "the fused set is the one half that had anything")
	require.Equal(t, candidateSeats+1, corpus.meaningsPulled,
		"the cosine stream is pulled once per seat, plus the one that finds them full")
}
