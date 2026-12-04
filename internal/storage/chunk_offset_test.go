package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The best chunk's line, carried beside the match's (2026-08-08).
//
// A hit has had one position, and for an EXACT hit that position is the literal
// substring's line, chosen deliberately by 1e9b753 because a matched span is a real span.
// 9b1634a measured a document where that is not where the answer is: the literal at line
// 179, the statement of the current value at line 11, inside the document's highest-cosine
// chunk. The reranker judges a 30-line window at the offset, so it had never seen it.
//
// ChunkOffset carries the second position. It changes no ordering and nothing displays it;
// the invariant these pin is that Offset is untouched.

func TestChunkOffset_AnExactHitCarriesBothPositions(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestChunkOffset_AnExactHitCarriesBothPositions")()
	e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
	s := chunkProject(t, e, map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	})
	lines := strings.Split(theQ2Shape, "\n")
	chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}},
		[]string{strings.Join(lines[:8], " "), strings.Join(lines[12:], " ")})

	// "MaxDepth" occurs literally on line 14, and the best chunk starts at line 13.
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "MaxDepth", "both", 10, "", "")
	require.NoError(t, err)
	var m SearchMatch
	for _, x := range res.Matches {
		if x.Path == "design-decisions.md" {
			m = x
		}
	}
	require.NotEmpty(t, m.Path)
	assert.Contains(t, []string{"exact", "both"}, m.Match)
	assert.Equal(t, 14, m.Offset, "the literal's own line is untouched — 1e9b753's rule")
	require.NotNil(t, m.ChunkOffset, "the chunk position was determined")
	assert.Equal(t, 13, *m.ChunkOffset, "and the best chunk's line is carried beside it")
	assert.NotEqual(t, m.Offset, *m.ChunkOffset,
		"an exact hit is the case where the two differ, which is why the field exists")
}

// For a hit whose position was DERIVED from the best chunk, the two agree — so nothing
// downstream builds a second window for it.
func TestChunkOffset_AgreesWithOffsetWhenTheOffsetCameFromTheChunk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestChunkOffset_AgreesWithOffsetWhenTheOffsetCameFromTheChunk")()
	e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
	s := chunkProject(t, e, map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	})
	lines := strings.Split(theQ2Shape, "\n")
	chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}},
		[]string{strings.Join(lines[:8], " "), strings.Join(lines[12:], " ")})

	// No literal substring, so this is not an exact hit.
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
		"orders nesting maxdepth limit", "both", 10, "", "")
	require.NoError(t, err)
	for _, m := range res.Matches {
		if m.Path != "design-decisions.md" {
			continue
		}
		assert.NotEqual(t, "exact", m.Match)
		assert.Equal(t, 13, m.Offset)
		require.NotNil(t, m.ChunkOffset)
		assert.Equal(t, m.Offset, *m.ChunkOffset,
			"derived from the same chunk, so there is no second place to look")
	}
}

// Every degrade path leaves it 0 — the same thing Offset's 0 has always meant. A position
// is never invented, and a consumer must fall back to the single window.
func TestChunkOffset_DegradesToZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestChunkOffset_DegradesToZero")()
	docs := map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	}
	const query = "how deep can orders nest maxdepth"

	t.Run("no vector half configured", func(t *testing.T) {
		s := chunkProject(t, nil, docs)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		for _, m := range res.Matches {
			assert.Nil(t, m.ChunkOffset, "nil, not zero: line 0 is a real chunk start")
		}
	})

	t.Run("embedding backend down", func(t *testing.T) {
		e := &chunkEmbedder{markers: []string{"maxdepth"}}
		s := chunkProject(t, e, docs)
		e.fail = true
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err, "a down backend degrades, it does not fail the search")
		assert.True(t, res.Degraded)
		for _, m := range res.Matches {
			assert.Nil(t, m.ChunkOffset, "nil, not zero: line 0 is a real chunk start")
		}
	})

	t.Run("document not yet embedded", func(t *testing.T) {
		e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
		s := chunkProject(t, e, docs)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		for _, m := range res.Matches {
			assert.Nil(t, m.ChunkOffset, "nil, not zero: line 0 is a real chunk start")
		}
	})
}

// The case the pointer exists for: the best chunk starts at line 0, which a zero sentinel
// cannot distinguish from "no chunk determined" — and line 0 is the opening chunk, where a
// report states its outcome. The first version of this change used a zero sentinel and
// discarded exactly this case; the measurement caught it.
func TestChunkOffset_LineZeroIsARealPosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestChunkOffset_LineZeroIsARealPosition")()
	// A purpose-built shape: the literal the query matches appears ONLY near the end,
	// while the opening chunk is the one closest to the query.
	var b strings.Builder
	b.WriteString("---\ntitle: alpha and beta, stated up front\n---\n\n")
	for i := 0; i < 12; i++ {
		b.WriteString("filler line that mentions nothing in particular\n")
	}
	b.WriteString("the phrase alpha beta zztail appears only here, at the end\n")
	doc := b.String()
	literalLine := strings.Count(doc[:strings.Index(doc, "alpha beta zztail")], "\n")

	e := &chunkEmbedder{markers: []string{"alpha", "beta", "gamma"}}
	s := chunkProject(t, e, map[string]string{
		"doc.md":   doc,
		"other.md": "an unrelated document.",
	})
	// Chunk 0 starts at LINE 0 and is closest to the query; the tail chunk is further.
	chunkIndex(t, s, e, "doc.md", [][2]int{{0, 4}, {16, 17}},
		[]string{"alpha beta", "alpha beta zztail gamma gamma"})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "alpha beta zztail", "both", 10, "", "")
	require.NoError(t, err)
	var m SearchMatch
	for _, x := range res.Matches {
		if x.Path == "doc.md" {
			m = x
		}
	}
	require.NotEmpty(t, m.Path)
	assert.Contains(t, []string{"exact", "both"}, m.Match)
	assert.Equal(t, literalLine, m.Offset, "the literal's line is still untouched")
	require.NotNil(t, m.ChunkOffset, "line 0 must be expressible, not read as absent")
	assert.Equal(t, 0, *m.ChunkOffset, "the opening chunk is a real position")
	assert.NotEqual(t, m.Offset, *m.ChunkOffset)
}

// TestExactModeAsksTheVectorStoreNothing is the other half of §1's move, and it is what
// makes routing mode:"exact" through the path free rather than a per-row index read.
//
// The same corpus, the same query and the same populated chunk index as
// TestChunkOffset_AnExactHitCarriesBothPositions — which is exactly what makes it a
// test: on that fixture the hybrid answer's row for this document carries a similarity
// and a chunk position, both obtained by reading and decoding the document's stored
// vectors. The exact answer's row carries neither.
//
// Not because the route branches on the mode — nothing in the conversion reads
// Q.Mode — but because BestPart measures against WHAT THE QUESTION EMBEDDED TO, and
// mode:"exact" never embeds. A question with no vector measures nothing, so the read
// that would produce nothing is not made (projectCorpus.bestChunkFor).
//
// The conversion therefore reads no store at all on this route: the phrase retrieval's
// findings are already in memory, the term instrument was never opened, the meaning map
// is empty, and this is the fourth. Every read exact mode makes is inside the substring
// walk — one index point-lookup and one os.ReadFile per candidate file, each opened and
// closed within the walk's own callback — so nothing is read underneath anything, which
// is why the nested-View shape has nothing to return through.
func TestExactModeAsksTheVectorStoreNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactModeAsksTheVectorStoreNothing")()
	e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
	s := chunkProject(t, e, map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	})
	lines := strings.Split(theQ2Shape, "\n")
	chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}},
		[]string{strings.Join(lines[:8], " "), strings.Join(lines[12:], " ")})

	// The guard: on this fixture the hybrid answer DOES carry both, so a mode:"exact"
	// answer carrying neither is the route not asking rather than the fixture having
	// nothing to give.
	hy, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "MaxDepth", "both", 10, "", "")
	require.NoError(t, err)
	var h SearchMatch
	for _, x := range hy.Matches {
		if x.Path == "design-decisions.md" {
			h = x
		}
	}
	require.NotNil(t, h.Similarity, "guard: the hybrid answer measures this document")
	require.NotNil(t, h.ChunkOffset)

	ex, err := s.SearchFiles("ns", "proj", "MaxDepth", "both", "", "")
	require.NoError(t, err)
	var m SearchMatch
	for _, x := range ex.Matches {
		if x.Path == "design-decisions.md" {
			m = x
		}
	}
	require.NotEmpty(t, m.Path, "the substring walk found it")
	assert.Equal(t, "exact", m.Match, "one derivation ran and the row says which")
	assert.Equal(t, 14, m.Offset, "the literal's own line, exactly as before")
	assert.Nil(t, m.Similarity, "no question was embedded, so nothing was measured")
	assert.Nil(t, m.ChunkOffset, "and no part was scored to have a position")
	assert.False(t, ex.Terms.Known, "and no term retrieval ran, so no coverage is claimed")
}
