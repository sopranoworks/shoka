package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestATermOnlyRowCarriesTheCosineMeasuredForIt is the contract clause at
// docs/contracts/mcp-v1.md#clause-search-similarity, held for the row the code used to drop it on.
//
// `similarity` is the file's real cosine to the query, computed for EVERY result, and its
// absence means the file has no stored vector. A term-only row broke both halves: the
// resolution of its position already measured the file's best part — Corpus.Locate reads
// the same pathChunkView BestPart reads — and the answer kept the span and threw the
// number away. So a document with a stored vector and a measured cosine reported none,
// which is the one thing a nil similarity is not allowed to mean.
func TestATermOnlyRowCarriesTheCosineMeasuredForIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATermOnlyRowCarriesTheCosineMeasuredForIt")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(path, content string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	// "beacon lantern" is nobody's substring, so neither document is a phrase match:
	// high.md is the meaning retrieval's and lamp.md is the term retrieval's alone.
	write("high.md", "beacon is the very topic here")
	write("lamp.md", "the lantern hangs quietly here")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon lantern": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	putVec := func(path, content string, v []float64) {
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0, document.Span{
				StartLine: 0, EndLine: 1, StartByte: 0, EndByte: len(content),
			}, v)}))
	}
	putVec("high.md", "beacon is the very topic here", []float64{1, 0, 0, 0})
	// Orthogonal to the question, so the meaning retrieval does not return it — and
	// STORED, which is what makes its missing similarity a defect rather than an
	// honest absence.
	putVec("lamp.md", "the lantern hangs quietly here", []float64{0, 0, 0, 1})
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)

	// Asked directly at search.BandNormal, not through SearchFilesHybrid: since open.md
	// item BC (2026-09-12) that door asks at BandLoose, which admits every document the
	// index holds — including lamp.md's orthogonal (cosine 0.0) vector — so lamp.md
	// would no longer be term-only THROUGH THAT DOOR. The clause this test holds
	// (a stored, measured cosine is never dropped from a term-only row) is a property
	// of the fusion itself and is still reachable by any caller who asks at a band that
	// excludes a low-cosine row — SearchFilesForAnswer's callers may choose BandNormal
	// or BandStrong — so it is exercised here at the band that actually produces a
	// term-only row, independent of what search_files itself now defaults to.
	res, err := s.searchHybrid(context.Background(), "ns", "proj", "beacon lantern", "content", 10, "", "", search.BandNormal, false, 0, nil)
	require.NoError(t, err)
	require.False(t, res.Degraded)

	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}
	require.Contains(t, byPath, "lamp.md", "guard: the term retrieval reached it")
	lamp := byPath["lamp.md"]
	require.Equal(t, "lexical", lamp.Match,
		"guard: the term retrieval alone found it, which is what makes it this row")

	chunks, err := st.FileChunks("lamp.md")
	require.NoError(t, err)
	require.Len(t, chunks, 1, "guard: the file HAS a stored vector")

	require.NotNil(t, lamp.Similarity,
		"a stored vector was measured against the question; the row must carry what was measured")
	assert.InDelta(t, 0.0, *lamp.Similarity, 1e-9,
		"and it is the real cosine — orthogonal is 0.0, which is not the same as absent")

	// The other half of the clause is unchanged: the meaning retrieval's own row keeps
	// its own number, and its cosine did not move.
	require.NotNil(t, byPath["high.md"].Similarity)
	assert.InDelta(t, 1.0, *byPath["high.md"].Similarity, 1e-9)
	// high.md shares "beacon" with the query, so the term retrieval measures it too
	// (a real, positive BM25 score) even though the meaning retrieval is what actually
	// seats it here — which makes this row item GP's own case, not a plain semantic
	// one: the label must say both rather than silently dropping the term half's fact.
	require.NotNil(t, byPath["high.md"].Lexical, "guard: the term retrieval measures high.md too (it shares \"beacon\")")
	assert.Equal(t, "lexical_semantic", byPath["high.md"].Match)
}

// TestAnAnswerThatStoppedAtItsLimitSaysSo is docs/contracts/mcp-v1.md#clause-search-truncated held on the
// shortfall it did not report.
//
// `truncated` means more documents matched than the answer holds. The answer used to
// build every row, order them, drop the additions past `limit`, and mark nothing — so
// forty documents matched, three were offered, and the answer said it was complete. The
// mark is one bit with two sources now: the gate refusing a seat, and the boundary
// refusing a row.
func TestAnAnswerThatStoppedAtItsLimitSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnAnswerThatStoppedAtItsLimitSaysSo")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for i := 0; i < 40; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("2026-08-%02d-doc%02d.md", i%28+1, i),
			"the lantern hangs quietly in the hall", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)

	// Two words, and no document carries them as a phrase — so every row is an ADDITION
	// and `limit` is the only thing bounding the answer.
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon lantern", "content", 3, "", "")
	require.NoError(t, err)
	require.Len(t, res.Matches, 3, "the caller asked for three additions")
	for _, m := range res.Matches {
		require.Equal(t, "lexical", m.Match, "%s: guard — every row here is an addition", m.Path)
	}
	require.True(t, res.Truncated,
		"forty documents carry a query term and three are offered: the answer STOPPED")
}

// TestTheLimitDoesNotBoundTheSubstringHalf is the exemption as a rule about what the
// answer RECEIVES rather than a condition inside a cutting loop
// (docs/contracts/mcp-v1.md#clause-search-superset). A substring match past `limit` is still offered,
// and an answer that offered every match still reports nothing.
func TestTheLimitDoesNotBoundTheSubstringHalf(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLimitDoesNotBoundTheSubstringHalf")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const substringMatches = 12
	for i := 0; i < substringMatches; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("2026-08-%02d-has%02d.md", i%28+1, i),
			"the lantern hangs quietly in the hall", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)

	// A one-word query every document contains: every row is a substring match, so
	// `limit` may bound none of them.
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "lantern", "content", 2, "", "")
	require.NoError(t, err)
	require.Len(t, res.Matches, substringMatches,
		"limit bounds the non-substring additions, never the substring matches")
	for _, m := range res.Matches {
		require.Contains(t, []string{"exact", "both"}, m.Match, m.Path)
	}
	require.Less(t, substringMatches, search.PhraseSeats, "guard: the walk's own ceiling never bit")

	// The answer nevertheless says it stopped, and the reason is not this test's
	// subject: twelve documents carry the term and the ranked half opened at twice the
	// caller's two, so candidates ranked outside it and did not get a seat. That is the
	// mark, and it is the SEATS' rather than the limit's — the exemption above is
	// untouched, and every substring match is still in the answer.
	//
	// This assertion used to read `require.False` on the reasoning that "every match
	// there is reached the answer, so the answer says nothing". Every match reaching the
	// answer is what the rows above pin; it is not what the mark reports. The old form
	// was the shape of the defect the mark's route had.
	require.True(t, res.Truncated,
		"the ranked half was offered twelve and holds four: something ranked outside it")
}
