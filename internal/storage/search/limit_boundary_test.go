package search

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// locatedChunk is what Corpus.Locate hands back for a term candidate whose position the
// corpus could resolve: a stored part. It is what makes the row ask BestPart.
func locatedChunk(t *testing.T, path string) document.Chunk {
	t.Helper()
	v, err := vector.New([]float64{1, 0})
	require.NoError(t, err)
	at, err := document.NewStoredChunk(document.NewFileRef(path), 0, document.Span{}, v, path)
	require.NoError(t, err)
	return at
}

// TestTheAnswerNeverMakesARowItWillNotOffer is the boundary as a boundary: a candidate
// past the caller's limit costs nothing, because the row is never made.
//
// BestPart is the read a row pays for, and testCorpus counts the calls. Before the limit
// was a boundary the answer built every row — one BestPart per candidate — ordered them
// and dropped the surplus, so the count was the SET's size. It is the ANSWER's size now.
func TestTheAnswerNeverMakesARowItWillNotOffer(t *testing.T) {
	corpus := &testCorpus{
		name:      "boundary",
		byTerms:   map[string]float64{},
		bestPart:  map[string]Retrieved{},
		byMeaning: map[string]Retrieved{},
	}
	q := askOf(t, corpus, "beacon", 2)
	set := q.candidates(10, aPool)
	for _, p := range []string{"a.md", "b.md", "c.md", "d.md", "e.md"} {
		key := "2026-01-01-" + p
		require.NoError(t, set.admit(locatedChunk(t, key), 1))
		corpus.byTerms[key] = 1
		corpus.bestPart[key] = Retrieved{At: locatedChunk(t, key), Score: 0.5}
	}

	res := set.MakeResult()
	require.Len(t, res.Matches, 2, "the caller asked for two additions")
	require.True(t, res.Truncated, "and three more were held back")
	require.Equal(t, 2, corpus.bestPartCalls,
		"one read per row the answer OFFERS, not one per candidate the set holds")
}

// TestALimitedAnswerStillHoldsEverySubstringMatch is the exemption at the boundary rather
// than in a cutting loop (docs/contracts/mcp-v1.md:535-538). Substring matches past the
// limit are received; additions past it are not; and the mark reports only the second.
func TestALimitedAnswerStillHoldsEverySubstringMatch(t *testing.T) {
	corpus := &testCorpus{name: "exempt", byPhrase: map[string]Retrieved{}, byTerms: map[string]float64{}}
	q := askOf(t, corpus, "beacon", 1)
	set := q.candidates(10, aPool)
	walked := []string{"w1.md", "w2.md", "w3.md"}
	for _, p := range walked {
		at := namedChunk(t, "2026-01-01-"+p, 0, p)
		require.NoError(t, set.admit(at, 1))
		corpus.byPhrase["2026-01-01-"+p] = Retrieved{At: at, Score: 1}
	}
	require.NoError(t, set.admit(namedChunk(t, "2026-01-01-add.md", 0, "add"), 1))
	corpus.byTerms["2026-01-01-add.md"] = 1

	res := set.MakeResult()
	require.Len(t, res.Matches, 4, "three substring matches, exempt, plus the one addition")
	require.False(t, res.Truncated, "nothing was held back")

	// Now two additions with room for one.
	require.NoError(t, set.admit(namedChunk(t, "2026-01-01-add2.md", 0, "add2"), 1))
	corpus.byTerms["2026-01-01-add2.md"] = 1
	res = set.MakeResult()
	require.Len(t, res.Matches, 4, "the substring half is untouched; the second addition is not")
	require.True(t, res.Truncated)
	held := map[string]string{}
	for _, m := range res.Matches {
		held[m.Path] = m.Match
	}
	for _, p := range walked {
		require.Equal(t, "exact", held["2026-01-01-"+p], "%s is a substring match and is never bounded", p)
	}
	require.Equal(t, "lexical", held["2026-01-01-add.md"], "the first addition kept its seat")
	require.NotContains(t, held, "2026-01-01-add2.md", "and the second is the one held back")
}

// TestTheOrderingsTiersAreWhatTheAnswerHolds records the one thing moving the limit to the
// boundary changed about the ORDER, so that it is pinned rather than discovered.
//
// orderByRanking's tiers and comparators are untouched. What moved is the POPULATION it
// sees: `anyLexical` — the switch between fusing two rankings and ordering by similarity
// alone — is now read off the rows the answer OFFERS rather than off every row the set
// could have produced. The two differ only when every offered row lacks a term score while
// some held-back candidate had one, which is the shape below.
func TestTheOrderingsTiersAreWhatTheAnswerHolds(t *testing.T) {
	corpus := &testCorpus{
		name:     "tiers",
		byTerms:  map[string]float64{"2026-01-01-late.md": 4},
		bestPart: map[string]Retrieved{},
		byMeaning: map[string]Retrieved{
			"2026-01-01-low.md":  {Score: 0.2},
			"2026-01-01-high.md": {Score: 0.9},
		},
	}
	q := askOf(t, corpus, "beacon", 2)
	set := q.candidates(10, aPool)
	// The ranking's order is low, high, late — the fusion's, not similarity's.
	for _, p := range []string{"low.md", "high.md", "late.md"} {
		require.NoError(t, set.admit(namedChunk(t, "2026-01-01-"+p, 0, p), 1))
	}

	res := set.MakeResult()
	require.Len(t, res.Matches, 2)
	require.True(t, res.Truncated)
	require.Equal(t, []string{"2026-01-01-high.md", "2026-01-01-low.md"},
		[]string{res.Matches[0].Path, res.Matches[1].Path},
		"no offered row carries a term score, so the one-axis ordering applies: similarity alone")
}
