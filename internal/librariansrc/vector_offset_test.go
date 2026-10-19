package librariansrc

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// bigDoc builds a document whose answer sits far from the top, so an offset of 0
// cannot reach it. This is the shape the 2026-08-01 diagnosis measured: an 82KB
// design log whose Handler material sat at line ~740 of 1,461 while search
// delivered the first 1,500 characters.
func bigDoc(needle string, needleLine int) string {
	lines := make([]string, 0, needleLine+40)
	for i := 0; i < needleLine; i++ {
		lines = append(lines, "filler prose that does not answer anything")
	}
	lines = append(lines, needle)
	for i := 0; i < 30; i++ {
		lines = append(lines, "trailing prose that does not answer anything either")
	}
	return strings.Join(lines, "\n")
}

// TestSemanticHit_OffsetReachesTheMatchedPassage is directive §3.1: for a semantic
// hit, the offset the search tool returns must point at the matched passage, and
// read(path, offset, limit) with that offset must return content containing the
// match. That is the promise three pieces of model-facing text already make.
//
// The position comes from the ANSWER now. It used to be read here — this adapter took a
// vector result's line span and sliced the document itself — and what that meant was
// two places deciding what an offset is. The promise is unchanged and so is what it is
// asserted against: read at the hit's own offset must land on the hit's own match.
func TestSemanticHit_OffsetReachesTheMatchedPassage(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSemanticHit_OffsetReachesTheMatchedPassage")()
	const needle = "The Handler is launched with a fixed command and no per-Order parameter."
	const needleLine = 400

	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "big.md", bigDoc(needle, needleLine))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	// The path located the chunk containing the needle and says so in its row.
	hs := &fakeAnswerer{res: answered(storage.SearchMatch{
		Path: "big.md", Match: "semantic", Similarity: sim(0.9),
		Offset: needleLine, Snippet: needle,
	})}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "no fulltext overlap whatsoever zzz", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)

	// The offset survives the adapter.
	assert.Equal(t, needleLine, hits[0].Offset,
		"the matched chunk's line must reach the model, not a pinned zero")

	// The snippet is real content, not the old placeholder.
	assert.Contains(t, hits[0].Snippet, "fixed command",
		"the snippet must show WHICH section matched")
	assert.NotEqual(t, "(semantic match)", hits[0].Snippet)

	// The promise itself: read at that offset returns the match.
	span, err := corpus.Read(context.Background(), "big.md", hits[0].Offset, 1)
	require.NoError(t, err)
	assert.Contains(t, string(span), needle,
		"read(path, hit.Offset, 1) must return the matched passage — this is the "+
			"contract the search tool description states")

	// And the defect this replaces: reading from the top does NOT reach it.
	top, err := corpus.Read(context.Background(), "big.md", 0, 50)
	require.NoError(t, err)
	assert.NotContains(t, string(top), needle,
		"guard: if the head of the document contained the needle the test would "+
			"pass for the wrong reason")
}

// TestLineBasesAgree pins the unit check directive §2.2 demanded, so a
// future change to either base fails here rather than silently sending the model
// one line away from every answer.
func TestLineBasesAgree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLineBasesAgree")()
	const doc = "line0\nline1\nline2\nline3"

	// chunking.Chunk.StartLine is 0-based inclusive...
	chunks := chunking.SplitHeadings(doc)
	require.NotEmpty(t, chunks)
	assert.Equal(t, 0, chunks[0].StartLine, "chunking must stay 0-based")

	// ...and SliceLines, which the read tool calls, skips exactly that many lines.
	assert.Equal(t, "line0", librarian.SliceLines(doc, 0, 1))
	assert.Equal(t, "line2", librarian.SliceLines(doc, 2, 1),
		"offset N must yield line N; any other base is an off-by-one on every hit")
}

// TestBothKindsOfHitMeanTheSameThing is directive §3.4: a mixed result set must not
// carry two meanings for Offset. Both hits are resolved by reading at their own offset,
// and both must land on their own match.
//
// The case a semantic hit the answer could not place (no span, no words) keeps the
// honest zero rather than an invented position is pinned on the same material by
// TestSearch_HybridSemanticHitWithNoSpan_KeepsTheHonestZero; the test that held it
// against this adapter's own span reading went with that reading.
func TestBothKindsOfHitMeanTheSameThing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBothKindsOfHitMeanTheSameThing")()
	const ftNeedle = "unmistakableKeyword appears here"
	const vecNeedle = "the semantically located passage"
	const ftLine, vecLine = 120, 200

	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "ft.md", bigDoc(ftNeedle, ftLine))
	write(t, s, "ns", "proj", "vec.md", bigDoc(vecNeedle, vecLine))
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "vec.md", Match: "semantic", Similarity: sim(0.9),
			Offset: vecLine, Snippet: vecNeedle},
		storage.SearchMatch{Path: "ft.md", Match: "exact", Offset: ftLine, Snippet: ftNeedle},
	)}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "unmistakableKeyword", 10)
	require.NoError(t, err)

	byPath := map[string]librarian.Hit{}
	for _, h := range hits {
		byPath[h.Path] = h
	}
	require.Contains(t, byPath, "ft.md", "fulltext hit")
	require.Contains(t, byPath, "vec.md", "vector-only hit")

	for path, needle := range map[string]string{"ft.md": ftNeedle, "vec.md": vecNeedle} {
		h := byPath[path]
		span, rerr := corpus.Read(context.Background(), path, h.Offset, 1)
		require.NoError(t, rerr)
		assert.Contains(t, string(span), needle,
			"%s: offset must mean the same thing on both paths", path)
	}
}
