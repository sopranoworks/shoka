package search

import (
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

// TestToCexactIsBoundedByNothing is the contract's clause, held by the shape rather
// than by a rule somebody applies afterwards.
//
// `limit` "bounds the non-substring additions, never the substring matches"
// (docs/contracts/mcp-v1.md:484-485). The two ranked derivations are seated because a
// fusion needs a pool; this one is fused with nothing, so its set is opened with no
// seats and a walk that found more documents than there are seats loses none of them.
func TestToCexactIsBoundedByNothing(t *testing.T) {
	corpus := &testCorpus{name: "walk"}
	for i := 0; i < candidateSeats*3; i++ {
		corpus.phrase = append(corpus.phrase,
			phraseFound(t, string(rune('a'+i%26))+string(rune('a'+i/26))+".md", i, "the words"))
	}

	q := askOf(t, corpus, "the words", 0)
	require.Equal(t, candidateSeats, q.Seats(), "the ranked derivations are seated")

	c, err := q.ToCexact()
	require.NoError(t, err)
	require.Equal(t, candidateSeats*3, c.Len(),
		"every document the walk found is held; the seats bound the fusion's pool, not this")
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
