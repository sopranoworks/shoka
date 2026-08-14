package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"

	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoEmbeddingPathAppliesNoVectorRule is the assertion the two-type split exists
// to make possible.
//
// With no embedding model there is no vector arithmetic anywhere in the search, so
// there is nothing for a vector rule to protect and none is applied. The lexical
// half is a ranking.LexicalSearchCandidates, whose method set (enforced by
// TestAddIsTheOnlyWayIn's R8 in the ranking package) contains no operation that reads
// a vector — so this is not a promise about what the code does today, it is a
// property of the type that carries the result.
//
// What is checked here is the consequence a caller sees: every document BM25 ranked
// reaches the caller, in BM25's order, with BM25's score, and none of them carries an
// invented similarity. 8cb435c is the commit that broke exactly this.
func TestNoEmbeddingPathAppliesNoVectorRule(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("phrase.md", "the beacon harbour was rebuilt last spring")
	write("terms-many.md", "harbour, harbour, harbour and one more harbour, plus a beacon")
	write("terms-few.md", "a single mention of the harbour, nothing else here at all")
	write("unrelated.md", "mountain paths and the long walk between them")

	require.False(t, s.VectorConfigured(), "the fixture is the no-embedding path")

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10)
	require.NoError(t, err)
	require.True(t, res.Degraded)
	require.Equal(t, "Semantic search is not configured; returning exact and term matches only.", res.Notice)

	got := map[string]SearchMatch{}
	for _, m := range res.Matches {
		got[m.Path] = m
		assert.Nil(t, m.Similarity, "%s carries a similarity on a path that computed none", m.Path)
	}
	require.Contains(t, got, "phrase.md", "the substring half reads the working tree and needs no vector")
	assert.Equal(t, "exact", got["phrase.md"].Match)
	require.Contains(t, got, "terms-many.md")
	require.Contains(t, got, "terms-few.md")
	require.NotContains(t, got, "unrelated.md", "BM25 scored it zero; it was never a candidate")

	// The order the caller gets is BM25's own, not a re-derivation: compare against
	// the half's output directly rather than against another ordering helper.
	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "beacon harbour", hybridCandidatePool)
	wantLexical := make([]string, 0, len(lexOrder))
	for _, h := range lexOrder {
		if h.Path != "phrase.md" { // the exact hit is not a lexical-only addition
			wantLexical = append(wantLexical, h.Path)
		}
		require.NotNil(t, got[h.Path].Lexical, "%s was ranked by BM25 and must carry its score", h.Path)
	}
	gotLexical := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		if m.Match == "lexical" {
			gotLexical = append(gotLexical, m.Path)
		}
	}
	require.Equal(t, wantLexical, gotLexical, "BM25's ranking is the result on this path")
}

// TestLexicalHalfIsUnconstrainedUntilItIsConverted follows one candidate through the
// seam the split introduced, with the vector index CONFIGURED, POPULATED and READY —
// the exact condition under which the removed admission rule used to fire.
//
// The half admits a document the index does not hold, because the lexical set has no
// vector rule to refuse it with. The conversion refuses it, because what comes after
// the conversion is MMR and a cosine. And the search still returns it, because being
// left out of a ranking is not being left out of a result. Three separate facts, one
// document, asserted in the order they happen.
func TestLexicalHalfIsUnconstrainedUntilItIsConverted(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("indexed.md", "a harbour beacon that the index already holds")
	write("unindexed.md", "another harbour beacon, never embedded at all")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"harbour beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("indexed.md", []byte("indexed.md"),
		[]vectorindex.ChunkVec{{Ordinal: 0, StartLine: 0, EndLine: 1, StartByte: 0, EndByte: 1 << 20, Vector: []float64{1, 0, 0, 0}}}))
	s.setVectorProjectReady("ns", "proj")

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "harbour beacon", hybridCandidatePool)
	paths := make([]string, 0, len(lexOrder))
	for _, h := range lexOrder {
		paths = append(paths, h.Path)
	}
	require.Contains(t, paths, "unindexed.md", "BM25 reads the working tree")

	// 1. The half admits it. No vector, no objection.
	half := lexicalHalfCandidates(lexOrder, s.log())
	require.Contains(t, half.Keys(), "unindexed.md")
	require.Equal(t, len(lexOrder), half.Len(), "the lexical set refuses nothing BM25 ranked")

	// 2. The conversion refuses it, and hands it back rather than dropping it.
	found := map[string]vectorindex.ChunkVec{
		"indexed.md": {Ordinal: 0, StartLine: 0, EndLine: 1, StartByte: 0, EndByte: 1 << 20, Vector: []float64{1, 0, 0, 0}},
	}
	ranked, unranked := ranking.FromLexicalSearchCandidates(half, func(prov ranking.Chunk) ([]float64, ranking.Chunk) {
		c, ok := found[prov.Key()]
		// The search resolves by comparing the offset against the stored BYTE span;
		// that comparison is stood in for here, because what this test is about is what
		// the CONVERSION does with the result, not how the part is found.
		at := prov.ByteOffset()
		if !ok || at < c.StartByte || at >= c.EndByte {
			// No stored part contains the position. The zero Chunk is what says so, and
			// it is the value the conversion refuses — which is how "the index holds no
			// part covering this" reaches the rejected side.
			return nil, ranking.Chunk{}
		}
		part, err := ranking.NewPart(c.Ordinal, at-c.StartByte)
		require.NoError(t, err)
		resolved, err := ranking.NewChunk(prov.File(), part, prov.ByteOffset())
		require.NoError(t, err)
		return c.Vector, resolved
	})
	require.Contains(t, ranked.Keys(), "indexed.md")
	require.NotContains(t, ranked.Keys(), "unindexed.md")
	require.Contains(t, unranked.Keys(), "unindexed.md",
		"a candidate the ranking cannot measure is returned, not discarded")

	// 3. The search returns it anyway, ranked by nothing, with no invented similarity.
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "harbour beacon", "content", 10)
	require.NoError(t, err)
	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}
	require.Contains(t, byPath, "unindexed.md")
	assert.Nil(t, byPath["unindexed.md"].Similarity)
	require.NotNil(t, byPath["unindexed.md"].Lexical)
	assert.Greater(t, *byPath["unindexed.md"].Lexical, 0.0)
	require.Contains(t, byPath, "indexed.md")
	require.NotNil(t, byPath["indexed.md"].Similarity)
}

// TestSemanticHalfRelevanceIsTheScansOwnSimilarity is the assertion that licenses
// recomputing the cosine in semanticHalfCandidates.
//
// The half is now built through ranking.CalcRelevanceBetween, so the ranking's
// relevance is a value the ranking computed rather than a number the search asserted.
// That is only a restructuring if the two numbers are the same number — and they are,
// exactly: vectorSearchChunksVecs returns a path's best-chunk similarity together with
// that same chunk's vector, and the two cosine loops accumulate the same products in
// the same order over the same operands.
//
// require.Equal on float64 is deliberate. A delta would pass while the two drifted,
// and drift is the thing being ruled out: the claim in the report is that no ordering
// and no similarity a caller sees changed, and an approximate equality would not
// support it.
func TestSemanticHalfRelevanceIsTheScansOwnSimilarity(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	const dims = 6
	query := []float64{0.31, -0.52, 0.11, 0.87, -0.04, 0.63}
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{"beacon": query}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})

	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < 8; i++ {
		path := fmt.Sprintf("doc%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, "a beacon and some other words here", nil)
		require.NoError(t, werr)
		chunks := make([]vectorindex.ChunkVec, 3)
		for c := range chunks {
			// Awkward on purpose: components of differing magnitude and sign, so a
			// summation order that differed anywhere would show up in the low bits.
			v := make([]float64, dims)
			for d := range v {
				v[d] = query[d]*float64(c+1)*0.37 + float64(d-i)*0.019 - 0.4
			}
			chunks[c] = vectorindex.ChunkVec{Ordinal: c, StartLine: c * 10, EndLine: c*10 + 9, Vector: v}
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.setVectorProjectReady("ns", "proj")

	sem, semChunks, _, err := s.vectorSearchChunksVecs(st, queryEmbeddingFor(t, query), hybridCandidatePool, nil)
	require.NoError(t, err)
	require.NotEmpty(t, sem, "the fixture must produce a semantic half to compare")

	half := semanticHalfCandidates(sem, semChunks, queryEmbeddingFor(t, query), s.log())
	require.Equal(t, len(sem), half.Len(), "every scan hit is ranked; none is refused")
	for _, r := range sem {
		require.Equal(t, r.Similarity, half.Relevance(r.Path),
			"%s: the recomputed cosine must be the scan's own, bit for bit", r.Path)
	}
}

// TestSemanticCandidateNamesTheChunkThatScoredIt checks that P is the RIGHT chunk and
// not merely a number the candidate now has room for.
//
// Each file is given three chunks whose similarity to the query is engineered to peak
// at a different, known ordinal, so a candidate that carried the first chunk, or the
// last, or a fixed one would fail here. The ordinal the candidate reports must be the
// one the scan's argmax actually chose — the same chunk whose vector scored the file,
// and whose span the result reports as the offset.
func TestSemanticCandidateNamesTheChunkThatScoredIt(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	const dims = 4
	query := []float64{1, 0, 0, 0}
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{"beacon": query}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	// file i's best chunk is ordinal i%3, and every other chunk of that file is
	// strictly worse against the query.
	wantOrdinal := map[string]int{}
	for i := 0; i < 6; i++ {
		path := fmt.Sprintf("doc%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, "a beacon in the text", nil)
		require.NoError(t, werr)
		best := i % 3
		wantOrdinal[path] = best
		chunks := make([]vectorindex.ChunkVec, 3)
		for c := range chunks {
			v := []float64{0.2, 1, 0, 0}
			if c == best {
				v = []float64{0.9, 0.1, 0, 0}
			}
			chunks[c] = vectorindex.ChunkVec{
				Ordinal: c, StartLine: c * 10, EndLine: c*10 + 9, Vector: v,
			}
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.setVectorProjectReady("ns", "proj")

	sem, semChunks, _, err := s.vectorSearchChunksVecs(st, queryEmbeddingFor(t, query), hybridCandidatePool, nil)
	require.NoError(t, err)
	require.Len(t, sem, 6, "every file clears the floor on this fixture")

	half := semanticHalfCandidates(sem, semChunks, queryEmbeddingFor(t, query), s.log())
	require.Equal(t, 6, half.Len())
	got := map[string]int{}
	for cd := range half.All() {
		got[cd.Key()] = cd.Chunk().Part().Ordinal()
	}
	require.Equal(t, wantOrdinal, got,
		"each candidate must name the chunk whose vector scored its file")

	// And the ordinal agrees with the span the result reports, which is the other
	// thing that would silently disagree if the chunk were taken from anywhere else.
	for _, r := range sem {
		require.Equal(t, wantOrdinal[r.Path]*10, r.StartLine, "%s", r.Path)
	}
}

// TestConvertedLexicalCandidateNamesThePartItsTermsAreIn is what
// TestLexicalCandidateNamesThePartItsTermsAreIn became.
//
// That test pinned an attribution the lexical half computed for itself, by partitioning
// each document a second time. The half no longer does that: it names a POSITION, and
// the resolution matches that position against the partition the index already holds.
// So the claim moves to where the part is now decided, and it is the same claim — the
// part must be the RIGHT one.
//
// Engineered as TestSemanticCandidateNamesTheChunkThatScoredIt is: each document puts the
// query's terms in a different, known section, so a candidate reporting a fixed part, the
// first, or the last fails. The offset is checked too, because it is part-relative and a
// document-relative one would still look plausible.
//
// # What changed when the byte span landed
//
// The claim did not; the unit did. The half hands out a byte offset, the store holds a
// byte span, and the part is the span that CONTAINS the offset — no line, and no document
// opened to find one. So the assertions that used to go through a converted line now go
// through the offset directly, and the part-relative offset they check is in bytes.
//
// The spans come from chunking.SplitHeadings over the same body the fixture wrote, which
// is what the embedder stores in production. Hand-written spans would have been a second
// opinion about where the sections are, and the point of the test is that there is only
// one.
func TestConvertedLexicalCandidateNamesThePartItsTermsAreIn(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	const filler = "mountain paths and the long walk between them, nothing else at all"
	const terms = "the beacon was rebuilt last spring, and the harbour with it; beacon again"
	bodyOf := func(where int) string {
		body := ""
		for sec := 0; sec < 3; sec++ {
			text := filler
			if sec == where {
				text = terms
			}
			body += fmt.Sprintf("# section %d\n\n%s\n\n", sec, text)
		}
		return body
	}

	wantOrdinal := map[string]int{}
	bodies := map[string]string{}
	for i := 0; i < 6; i++ {
		path := fmt.Sprintf("doc%d.md", i)
		where := i % 3
		bodies[path] = bodyOf(where)
		_, err := s.Write(ctx, "sess", "ns", "proj", path, bodies[path], nil)
		require.NoError(t, err)
		wantOrdinal[path] = where
	}

	const dims = 4
	query := []float64{1, 0, 0, 0}
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{"beacon harbour": query}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	parts := map[string][]chunking.Chunk{}
	for path, body := range bodies {
		split := chunking.SplitHeadings(body, 0)
		require.Len(t, split, 3, "%s: the fixture is three heading sections", path)
		parts[path] = split
		chunks := make([]vectorindex.ChunkVec, len(split))
		for c, ch := range split {
			// Distinct vectors, and the BEST one is deliberately NOT the one holding the
			// terms: a resolution that quietly fell back to the best chunk would pass
			// this test if they agreed.
			v := []float64{0.1, 0, 0, 0}
			v[(c+1)%dims] = 1
			chunks[c] = vectorindex.ChunkVec{
				Ordinal:   ch.Ordinal,
				StartLine: ch.StartLine,
				EndLine:   ch.EndLine,
				StartByte: ch.StartByte,
				EndByte:   ch.EndByte,
				Vector:    v,
			}
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.setVectorProjectReady("ns", "proj")

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "beacon harbour", hybridCandidatePool)
	require.Len(t, lexOrder, 6, "every document is ranked; the fixture measures all of them")

	// The half hands out BYTE offsets, and there is nothing between them and the
	// resolution: the map is a projection of the ranking, not a conversion of it.
	lexAt := lexicalOffsets(lexOrder)
	require.Len(t, lexAt, 6)
	for _, h := range lexOrder {
		require.Equal(t, h.At, lexAt[h.Path], "%s: the byte offset is carried, not recomputed", h.Path)
		want := parts[h.Path][wantOrdinal[h.Path]]
		require.GreaterOrEqual(t, h.At, want.StartByte,
			"%s: the offset must land inside the section holding the terms", h.Path)
		require.Less(t, h.At, want.EndByte, "%s: and not past its end", h.Path)
	}

	// The search's own wiring: the position resolves inside the read that yields the
	// vector, and that read opens no document.
	chunks := make(map[string]chunkRef, len(lexOrder))
	for _, h := range lexOrder {
		v := s.chunkVecsForPath(st, h.Path, queryEmbeddingFor(t, query), lexAt[h.Path])
		require.True(t, v.Resolved, "%s: no stored part contains byte %d", h.Path, lexAt[h.Path])
		part, ok := resolvedChunkAt(h.Path, v.At, lexAt[h.Path], s.log())
		require.True(t, ok)
		chunks[h.Path] = chunkRef{Vector: v.At.Vector, Chunk: part}
	}
	converted := rankableLexicalHalf(lexicalHalfCandidates(lexOrder, s.log()), chunks, s.log())
	require.Equal(t, 6, converted.Len(), "every candidate resolved")

	got := map[string]int{}
	for cd := range converted.All() {
		require.True(t, cd.Chunk().Resolved())
		want := parts[cd.Key()][wantOrdinal[cd.Key()]]
		require.Equal(t, lexAt[cd.Key()]-want.StartByte, cd.Chunk().Part().Offset(),
			"%s: the offset is relative to the PART, not to the document", cd.Key())
		if want.Ordinal > 0 {
			require.NotEqual(t, cd.Chunk().ByteOffset(), cd.Chunk().Part().Offset(),
				"%s: a document-relative offset would be a different number here, and is not it", cd.Key())
		}
		require.Equal(t, lexAt[cd.Key()], cd.Chunk().ByteOffset(),
			"%s: and the byte offset the scan saw survives the resolution untouched", cd.Key())
		got[cd.Key()] = cd.Chunk().Part().Ordinal()
	}
	require.Equal(t, wantOrdinal, got,
		"each converted candidate must name the part its query terms are in")
}

// TestNoEmbeddingPathReportsNoPosition is §5's other half: a provisional chunk carries a
// real byte offset, nothing converts it, and none of it reaches the caller.
//
// With no embedder there is no partition, so there is nothing to resolve the position
// against — the search has already returned before any part is looked at — and nothing
// to report. The offset a lexical hit reports stays 0 with a nil
// ChunkOffset, which is what "no position was determined" has always meant here.
func TestNoEmbeddingPathReportsNoPosition(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("doc%d.md", i),
			"# title\n\nfiller line\n\n# body\n\nthe beacon was rebuilt, and the harbour with it\n", nil)
		require.NoError(t, err)
	}
	require.False(t, s.VectorConfigured())

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "beacon harbour", hybridCandidatePool)
	require.NotEmpty(t, lexOrder)
	for _, h := range lexOrder {
		require.Positive(t, h.At, "%s: the half did find a position", h.Path)
	}
	require.Nil(t, lexicalOffsets(nil),
		"with nothing ranked there is no position to resolve, and no document is opened")
	for cd := range lexicalHalfCandidates(lexOrder, s.log()).All() {
		require.False(t, cd.Chunk().Resolved(), "%s: there is no partition to resolve against", cd.Key())
	}

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10)
	require.NoError(t, err)
	lexical := 0
	for _, m := range res.Matches {
		if m.Match == "lexical" {
			lexical++
			assert.Equal(t, 0, m.Offset, "%s: the reported offset is unchanged", m.Path)
			assert.Nil(t, m.ChunkOffset, "%s", m.Path)
		}
	}
	require.Equal(t, 3, lexical, "all three reach the caller as lexical additions")
}
