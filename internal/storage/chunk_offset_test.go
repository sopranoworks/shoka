package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The best chunk's line, carried beside the match's (2026-08-08).
//
// A hit has had one position, and for an EXACT hit that position is the literal
// substring's line, chosen deliberately by c59fe0d because a matched span is a real span.
// 125681f measured a document where that is not where the answer is: the literal at line
// 179, the statement of the current value at line 11, inside the document's highest-cosine
// chunk. The reranker judges a 30-line window at the offset, so it had never seen it.
//
// ChunkOffset carries the second position. It changes no ordering and nothing displays it;
// the invariant these pin is that Offset is untouched.

func TestChunkOffset_AnExactHitCarriesBothPositions(t *testing.T) {
	e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
	s := chunkProject(t, e, map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	})
	lines := strings.Split(theQ2Shape, "\n")
	chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}},
		[]string{strings.Join(lines[:8], " "), strings.Join(lines[12:], " ")})

	// "MaxDepth" occurs literally on line 14, and the best chunk starts at line 13.
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "MaxDepth", "both", 10)
	require.NoError(t, err)
	var m SearchMatch
	for _, x := range res.Matches {
		if x.Path == "design-decisions.md" {
			m = x
		}
	}
	require.NotEmpty(t, m.Path)
	assert.Contains(t, []string{"exact", "both"}, m.Match)
	assert.Equal(t, 14, m.Offset, "the literal's own line is untouched — c59fe0d's rule")
	require.NotNil(t, m.ChunkOffset, "the chunk position was determined")
	assert.Equal(t, 13, *m.ChunkOffset, "and the best chunk's line is carried beside it")
	assert.NotEqual(t, m.Offset, *m.ChunkOffset,
		"an exact hit is the case where the two differ, which is why the field exists")
}

// For a hit whose position was DERIVED from the best chunk, the two agree — so nothing
// downstream builds a second window for it.
func TestChunkOffset_AgreesWithOffsetWhenTheOffsetCameFromTheChunk(t *testing.T) {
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
		"orders nesting maxdepth limit", "both", 10)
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
	docs := map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	}
	const query = "how deep can orders nest maxdepth"

	t.Run("no vector half configured", func(t *testing.T) {
		s := chunkProject(t, nil, docs)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10)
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
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10)
		require.NoError(t, err, "a down backend degrades, it does not fail the search")
		assert.True(t, res.Degraded)
		for _, m := range res.Matches {
			assert.Nil(t, m.ChunkOffset, "nil, not zero: line 0 is a real chunk start")
		}
	})

	// A document with no chunks in the index is not evaluated at all, so the question
	// of what offset to claim for it never arises — which is a stronger answer than the
	// one this subtest used to assert (returned, with a nil ChunkOffset).
	t.Run("document not yet embedded", func(t *testing.T) {
		e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
		s := chunkProject(t, e, docs) // writes the documents; indexes none of them
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10)
		require.NoError(t, err)
		assert.Empty(t, res.Matches, "nothing is indexed, so nothing is a candidate")
	})
}

// The case the pointer exists for: the best chunk starts at line 0, which a zero sentinel
// cannot distinguish from "no chunk determined" — and line 0 is the opening chunk, where a
// report states its outcome. The first version of this change used a zero sentinel and
// discarded exactly this case; the measurement caught it.
func TestChunkOffset_LineZeroIsARealPosition(t *testing.T) {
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

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "alpha beta zztail", "both", 10)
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
