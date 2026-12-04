package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// A lexical hit is excerpted from its nearest chunk.
//
// BM25 ranks whole documents and determines no span, so on its own a lexical hit carries
// offset 0 and the head of the file — where the YAML frontmatter is. A judgement
// asked about a question's answering document is then shown its title and tags,
// while `MaxDepth = 3` sits at line 36 and never reaches the model.
//
// The position is not found by looking for the query's terms — a term's position is where
// the word is, not where the answer is. The document's own chunk vectors already answer the
// right question and are already stored.

// chunkEmbedder is a deterministic stand-in for the embedding backend: it embeds by counting
// a few marker words, so "nearest chunk" is exactly computable in a test without a model.
type chunkEmbedder struct {
	markers []string
	fail    bool
	calls   int
}

func (e *chunkEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	v, err := e.raw(ctx, text)
	if err != nil {
		return nil, err
	}
	return vector.New(v)
}

func (e *chunkEmbedder) raw(_ context.Context, text string) ([]float64, error) {
	e.calls++
	if e.fail {
		return nil, fmt.Errorf("embedding backend is down")
	}
	v := make([]float64, len(e.markers))
	low := strings.ToLower(text)
	for i, m := range e.markers {
		v[i] = float64(strings.Count(low, m))
	}
	return v, nil
}

func chunkProject(t *testing.T, e *chunkEmbedder, docs map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range docs {
		nsWrite(t, s, "ns", "proj", p, body)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	if e != nil {
		s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "test-embed", Provider: "test",
			Dimensions: len(e.markers)})
	}
	return s
}

// chunkIndex writes chunk vectors for a file directly, so the test controls the spans
// without waiting on the worker.
func chunkIndex(t *testing.T, s *FSGitStorage, e *chunkEmbedder, path string, spans [][2]int, texts []string) {
	t.Helper()
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NotNil(t, st, "vector store must be available")
	// The record carries the part's BYTE span beside its line span — every record the
	// store writes does, from the splitter — and the excerpt is grown over the bytes
	// (document.Chunk.Excerpt). This fixture used to write the line span alone, which was
	// a record shape the store never produced and one the old reader papered over by
	// converting lines to bytes at read time; it names the bytes the lines cover now.
	content, err := s.ReadFile("ns", "proj", path)
	require.NoError(t, err)
	lines := strings.SplitAfter(content, "\n")
	byteAt := func(line int) int {
		off := 0
		for i := 0; i < line && i < len(lines); i++ {
			off += len(lines[i])
		}
		return off
	}
	chunks := make([]document.Chunk, 0, len(spans))
	for i, sp := range spans {
		v, verr := e.raw(context.Background(), texts[i])
		require.NoError(t, verr)
		ev, everr := vector.New(v)
		if everr != nil {
			// A marker-less text embeds to the zero vector, which the constructor
			// refuses — the same chunk the old scan skipped on every read, refused
			// once where the value would have been made. Not storing it is the
			// behaviour the search always saw: no score and no resolution from it.
			continue
		}
		// Ordinal is the chunk's KEY in the store (chunkKey(path, ordinal)). Leaving it
		// zero made every chunk overwrite the last, so a fixture that meant to store two
		// stored one — which is a fixture silently weaker than it reads.
		chunks = append(chunks, mustStoredChunk(t, path, i,
			document.Span{StartLine: sp[0], EndLine: sp[1], StartByte: byteAt(sp[0]), EndByte: byteAt(sp[1])}, ev.Values()))
	}
	require.NoError(t, st.PutFileChunks(path, []byte("hash"), chunks))
}

// theQ2Shape is a document with frontmatter at the head and the answer deep in the body.
const theQ2Shape = `---
title: "Sub-order hierarchy — design decisions before implementation"
summary: >-
  Records the two open design questions' resolutions and the create_order approach.
status: active
tags: [progress, sub-order, hierarchy, mcp, create_order, timeline]
---

# Sub-order hierarchy

Some background about orders and the store that does not settle anything.

## Decision 1 — depth limit

MaxDepth = 3. Root Order = depth 0; a child = parent.Depth + 1; creation is
rejected when the new child would exceed depth 3.
`

func TestLexicalExcerpt_ComesFromTheNearestChunk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLexicalExcerpt_ComesFromTheNearestChunk")()
	e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
	s := chunkProject(t, e, map[string]string{
		"design-decisions.md": theQ2Shape,
		// A second document so the query has a lexical ranking to produce.
		"other.md": "Orders and the store, mentioned without any decision.",
	})
	lines := strings.Split(theQ2Shape, "\n")
	head := strings.Join(lines[:8], " ")  // frontmatter
	body := strings.Join(lines[12:], " ") // the decision
	chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}}, []string{head, body})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "how deep can orders nest maxdepth", "both", 10, "", "")
	require.NoError(t, err)

	var got SearchMatch
	for _, m := range res.Matches {
		if m.Path == "design-decisions.md" {
			got = m
		}
	}
	require.NotEmpty(t, got.Path, "the document must be returned")
	require.NotNil(t, got.Lexical, "and it must be a lexical hit")

	// Without the chunk the offset would be 0 and the snippet the frontmatter.
	assert.Equal(t, 13, got.Offset, "the offset is the nearest chunk's start line, not 0")
	assert.Contains(t, got.Snippet, "MaxDepth = 3",
		"the excerpt contains the answer, not the title")
	assert.NotContains(t, got.Snippet, "tags:", "and is no longer the frontmatter")

	// And a read at the returned offset lands on it — the promise the read tool's
	// description makes to the model.
	at := strings.Split(theQ2Shape, "\n")[got.Offset-1:]
	assert.Contains(t, strings.Join(at, "\n"), "MaxDepth = 3",
		"reading at the returned offset must land on the answer")
}

// TestLexicalExcerpt_DegradesToOffsetZero covers the three cases where no position can
// be found. Each must return the document with offset 0 — the behaviour without an
// excerpt — and the search must still succeed. A position is never invented.
func TestLexicalExcerpt_DegradesToOffsetZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLexicalExcerpt_DegradesToOffsetZero")()
	docs := map[string]string{
		"design-decisions.md": theQ2Shape,
		"other.md":            "Orders and the store, mentioned without any decision.",
	}
	const query = "how deep can orders nest maxdepth"

	t.Run("no vector half configured", func(t *testing.T) {
		s := chunkProject(t, nil, docs)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err, "the search must still succeed")
		require.NotEmpty(t, res.Matches)
		for _, m := range res.Matches {
			if m.Lexical != nil && m.Similarity == nil {
				assert.Zero(t, m.Offset, "no vector half ⇒ no position is claimed")
			}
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
			assert.Zero(t, m.Offset, "a down backend ⇒ no position is claimed")
		}
	})

	t.Run("document not yet embedded", func(t *testing.T) {
		e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
		s := chunkProject(t, e, docs)
		// A vector store exists but this document has no chunks in it.
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		for _, m := range res.Matches {
			assert.Zero(t, m.Offset, "an unchunked document ⇒ no position is claimed")
		}
	})
}

// TestLexicalExcerpt_WhoWinsWhenAHitIsMoreThanOneKind pins who wins when a hit is more
// than one kind; there are two answers because there are three kinds of hit.
//
//   - EXACT keeps the substring's own position. That is a real matched span and a more
//     precise one than a chunk's start; nothing here touches it.
//   - LEXICAL AND SEMANTIC: the semantic branch runs first and the lexical loop skips a
//     path already merged, so the matched chunk wins. The two cannot disagree — both are
//     the best chunk of the same document against the same query vector — and it is
//     computed once.
func TestLexicalExcerpt_WhoWinsWhenAHitIsMoreThanOneKind(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLexicalExcerpt_WhoWinsWhenAHitIsMoreThanOneKind")()
	newProject := func(t *testing.T) (*FSGitStorage, *chunkEmbedder) {
		e := &chunkEmbedder{markers: []string{"maxdepth", "depth"}}
		s := chunkProject(t, e, map[string]string{
			"design-decisions.md": theQ2Shape,
			"other.md":            "Orders and the store, mentioned without any decision.",
		})
		lines := strings.Split(theQ2Shape, "\n")
		chunkIndex(t, s, e, "design-decisions.md", [][2]int{{1, 8}, {13, 17}},
			[]string{strings.Join(lines[:8], " "), strings.Join(lines[12:], " ")})
		return s, e
	}

	t.Run("an exact hit keeps its substring position", func(t *testing.T) {
		s, _ := newProject(t)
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
		assert.Equal(t, 14, m.Offset,
			"the literal is on line 14; a real matched span is more precise than a chunk start")
	})

	t.Run("lexical and semantic: the matched chunk wins, computed once", func(t *testing.T) {
		s, e := newProject(t)
		before := e.calls
		// No literal substring in the document, so this is not an exact hit.
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
			"orders nesting maxdepth limit", "both", 10, "", "")
		require.NoError(t, err)
		var m SearchMatch
		for _, x := range res.Matches {
			if x.Path == "design-decisions.md" {
				m = x
			}
		}
		require.NotEmpty(t, m.Path)
		assert.NotEqual(t, "exact", m.Match)
		assert.Equal(t, 13, m.Offset, "the matched chunk's start line")
		assert.Contains(t, m.Snippet, "MaxDepth = 3")
		assert.Equal(t, 1, e.calls-before,
			"the QUERY is embedded once; the document is not re-embedded")
	})
}
