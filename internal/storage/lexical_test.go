package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLexicalTokens_SplitsUnderscore pins the tokenisation decision. "handler_agent"
// was one of the queries a model actually issued; as a single token it matched no
// document in the measured corpus and scored nothing at all.
func TestLexicalTokens_SplitsUnderscore(t *testing.T) {
	assert.Equal(t, []string{"handler", "agent"}, lexicalTokens("handler_agent"))
	assert.Equal(t, []string{"model", "haiku"}, lexicalTokens("--model haiku"))
	assert.Equal(t, []string{"handler", "agent", "per", "order"}, lexicalTokens("Handler agent per Order"))
	assert.Empty(t, lexicalTokens("--- ///"))
}

// TestSearchFilesHybrid_MultiWordQueryFindsWhatSubstringCannot is the defect this
// scoring exists for. The substring half asks whether a file contains the query as
// ONE literal phrase, so a multi-word query finds nothing even when every one of
// its terms is present — over the measured corpus "Handler agent per Order"
// matched 0 of 113 files.
func TestSearchFilesHybrid_MultiWordQueryFindsWhatSubstringCannot(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	write := func(p, body string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", p, body, nil)
		require.NoError(t, err)
	}
	// Contains every term, never as the phrase.
	write("answer.md", "The handler is launched by the agent. Each order carries its own settings, per order.")
	write("other.md", "Completely unrelated prose about deployment pipelines and caching.")

	exact, err := exactSearch(s, "ns", "proj", textQuery(t, "handler agent per order"), "content")
	require.NoError(t, err)
	assert.Empty(t, exact, "the substring half finds nothing — this is the defect")

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "handler agent per order", "content", 10, "", "")
	require.NoError(t, err)
	var found *SearchMatch
	for i := range res.Matches {
		if res.Matches[i].Path == "answer.md" {
			found = &res.Matches[i]
		}
	}
	require.NotNil(t, found, "term-level scoring must surface it")
	assert.Equal(t, "lexical", found.Match, "surfaced by terms alone: neither phrase nor vector")
	require.NotNil(t, found.Lexical)
	assert.Greater(t, *found.Lexical, 0.0)
	assert.Nil(t, found.Similarity, "no vector index configured — nil, never a fake 0.0")
	assert.Equal(t, 0, found.Offset, "BM25 scores a document, not a passage: no position is claimed")
}

// TestOrderHybrid_WithoutLexicalIsUnchanged: every caller that predates term
// scoring must be byte-identical. Similarity-only input keeps similarity-only
// ordering.
func TestOrderHybrid_WithoutLexicalIsUnchanged(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	in := []SearchMatch{
		{Path: "c.md", Similarity: f(0.1)},
		{Path: "a.md", Similarity: f(0.9)},
		{Path: "nil.md"},
		{Path: "b.md", Similarity: f(0.5)},
	}
	out := OrderHybrid(in)
	assert.Equal(t, []string{"a.md", "b.md", "c.md", "nil.md"},
		[]string{out[0].Path, out[1].Path, out[2].Path, out[3].Path})
}

// TestOrderHybrid_FusesRanksNotScores: a cosine and a BM25 score are not on a
// comparable scale, so they are combined by RANK. A document ranked well by BOTH
// beats one ranked best by only one.
func TestOrderHybrid_FusesRanksNotScores(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	in := []SearchMatch{
		// best cosine, no term match
		{Path: "sem-only.md", Similarity: f(0.99)},
		// enormous BM25 (unbounded scale), no vector
		{Path: "lex-only.md", Lexical: f(430.0)},
		// second on both
		{Path: "both.md", Similarity: f(0.90), Lexical: f(400.0)},
	}
	out := OrderHybrid(in)
	assert.Equal(t, "both.md", out[0].Path,
		"agreement across signals outranks being first on one of them; a raw 430 "+
			"must not simply dominate a 0.99 by being a bigger number")
	assert.Len(t, out, 3, "nothing is dropped")
}

// TestSearchFilesHybrid_ExactMatchesSurviveTheTrim: the documented promise is that
// hybrid recall is a strict superset of exact recall. The wider candidate pool the
// fusion ranks over must not change that.
func TestSearchFilesHybrid_ExactMatchesSurviveTheTrim(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	for _, p := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		_, err := s.Write(ctx, "sess", "ns", "proj", p+".md", "beacon appears here", nil)
		require.NoError(t, err)
	}
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 3, "", "")
	require.NoError(t, err)
	assert.Len(t, res.Matches, 12, "every exact match survives a limit of 3")
}
