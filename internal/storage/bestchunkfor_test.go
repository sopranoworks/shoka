package storage

// BestChunkFor: the exported lookup behind the reranker's question-anchored judged
// window (2026-08-10). It answers "which part of this file is closest to THIS vector"
// from the chunk vectors the index already stores — one map lookup, no embedding call —
// and reports absence honestly, because the caller's fallback is the anchors it already
// had and a fabricated line 0 would silently replace them with the title page.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

func TestBestChunkFor_NamesTheClosestStoredChunk(t *testing.T) {
	e := &chunkEmbedder{markers: []string{"alpha", "beta"}}
	s := chunkProject(t, e, map[string]string{"doc.md": theQ2Shape})
	defer s.Close()
	// Cosine ranks by DIRECTION: the probe "beta" is colinear with the pure-beta chunk
	// at line 20 (cosine 1.0) and progressively less aligned with the mixed and the
	// alpha-only chunks — so the right answer is the LAST chunk, which also guards
	// against an implementation that stops at the first stored chunk.
	chunkIndex(t, s, e, "doc.md", [][2]int{{0, 10}, {10, 20}, {20, 30}},
		[]string{"alpha alpha", "alpha beta", "beta beta"})

	raw, err := e.raw(context.Background(), "beta")
	require.NoError(t, err)
	ev, err := vector.New(raw)
	require.NoError(t, err)
	start, ok := s.BestChunkFor("ns", "proj", "doc.md", queryFor(t, ev))
	require.True(t, ok)
	assert.Equal(t, 20, start, "the chunk closest to the vector, not the first or the best-for-anything-else")
}

func TestBestChunkFor_AbsenceIsReportedNotInvented(t *testing.T) {
	e := &chunkEmbedder{markers: []string{"alpha", "beta"}}
	s := chunkProject(t, e, map[string]string{"doc.md": theQ2Shape, "other.md": "# Other\n\nBody."})
	defer s.Close()
	chunkIndex(t, s, e, "doc.md", [][2]int{{0, 10}}, []string{"alpha"})

	raw, err := e.raw(context.Background(), "alpha")
	require.NoError(t, err)
	ev, err := vector.New(raw)
	require.NoError(t, err)

	_, ok := s.BestChunkFor("ns", "proj", "other.md", queryFor(t, ev))
	assert.False(t, ok, "a file with no stored chunks has no anchor")

	_, ok = s.BestChunkFor("ns", "proj", "doc.md", queryFor(t, nil))
	assert.False(t, ok, "no vector cannot rank anything")

	_, ok = s.BestChunkFor("ns", "nosuch", "doc.md", queryFor(t, ev))
	assert.False(t, ok, "a project with no vector index has no anchor")
}

// queryFor names the test's question with whatever vector the case is about —
// including none, which is the "question with no usable embedding" case and reports
// absence through Cosine's own judgement rather than a caller check.
func queryFor(t *testing.T, ev *vector.EvaluationVector) document.Query {
	t.Helper()
	q, err := document.NewQuery("the question", ev)
	require.NoError(t, err)
	return q
}
