package storage

import (
	"context"
	"fmt"
	"sort"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoEmbeddingPathAppliesNoVectorRule is the assertion the path is arranged to
// make possible.
//
// With no embedding model there is no vector arithmetic anywhere in the search, so
// there is nothing for a vector rule to protect and none is applied. The question is
// ToClex's — a whole derivation, not a damaged ToCvec — and the gate that seats its
// candidates has no vector rule at all, so there is nothing for a well-meaning hand to
// hoist over the path (which is what e18b6d7 did).
//
// What is checked here is the consequence a caller sees: every document BM25 ranked
// reaches the caller, in BM25's order, with BM25's score, and none of them carries an
// invented similarity. e18b6d7 is the commit that broke exactly this.
func TestNoEmbeddingPathAppliesNoVectorRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoEmbeddingPathAppliesNoVectorRule")()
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

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10, "", "")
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
	lexHalf := termsOf(t, s, "ns", "proj", "beacon harbour")
	wantLexical := make([]string, 0, lexHalf.Len())
	for _, path := range lexHalf.Keys() {
		if path != "phrase.md" { // the exact hit is not a lexical-only addition
			wantLexical = append(wantLexical, path)
		}
		require.NotNil(t, got[path].Lexical, "%s was ranked by BM25 and must carry its score", path)
	}
	gotLexical := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		if m.Match == "lexical" {
			gotLexical = append(gotLexical, m.Path)
		}
	}
	require.Equal(t, wantLexical, gotLexical, "BM25's ranking is the result on this path")
}

// TestATermCandidateTheIndexDoesNotHoldStaysInTheRanking follows one document
// through the whole derivation, with the vector index CONFIGURED, POPULATED and READY
// — the exact condition under which the removed admission rule used to fire.
//
// # What this test used to assert, and why it changed
//
// It was TestLexicalHalfIsUnconstrainedUntilItIsConverted, and it asserted three
// things: the lexical half admits a document the index does not hold; the CONVERSION
// to the vector-constrained set refuses it; and the search returns it anyway, ranked
// by nothing. The conversion existed because the two derivations returned two
// different types and one of them guaranteed a vector.
//
// There is one candidate set now and the vector requirement lives where the cosine is
// computed, so the middle fact has nothing to happen to. The document is admitted, it
// stays in the ranking through MMR and the fusion — neither of which reads a vector at
// the shipped parameters — and it reaches the caller with no invented similarity. That
// is strictly more than it used to get: it used to be ranked by nothing.
func TestATermCandidateTheIndexDoesNotHoldStaysInTheRanking(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATermCandidateTheIndexDoesNotHoldStaysInTheRanking")()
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
		[]document.Chunk{mustStoredChunk(t, "indexed.md", 0, wideSpan(), []float64{1, 0, 0, 0})}))
	s.concludeVectorPass("ns", "proj", 0, 0)

	// 1. The gate seats it. No vector, no objection — the gate has no vector rule.
	q, _ := askProject(t, s, "ns", "proj", "harbour beacon", 0)
	half, err := q.ToClex()
	require.NoError(t, err)
	require.Contains(t, half.Keys(), "unindexed.md", "BM25 reads the working tree")
	require.False(t, positionOf(half, "unindexed.md").Resolved(),
		"the term derivation has no partition, so its position names no part")
	require.Nil(t, positionOf(half, "unindexed.md").Vector())

	// 2. It survives the whole derivation, vectorless, because nothing between here
	//    and the answer takes a cosine over it.
	fused, _, err := q.ToCvec(ctx)
	require.NoError(t, err)
	require.Contains(t, fused.Keys(), "unindexed.md",
		"a file the index does not hold must still be ranked; that is what e18b6d7 lost")

	// 3. The search returns it, with no invented similarity.
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "harbour beacon", "content", 10, "", "")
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

// TestNoRankedHitIsLostBecomingACandidate holds the half's assembly to the ranking
// it was handed: a hit that would have survived as a slice element survives as a
// candidate, for the inputs the half actually produces.
//
// The gate has three refusals the ranked slice does not — a chunk that names nothing,
// a duplicate key, and the seats being taken — and a candidate refused for either of
// the first two would be LOST on the no-embedding path, where the term derivation IS
// the answer's ranking. The code argues both unreachable from this input (lexicalRank keys are the
// term table's paths, unique; termLine returns a recorded line or 0); this is
// the argument asserted rather than trusted, against the ranking's OWN output —
// lexicalRank over the same statistics, truncated as the half truncates — key for
// key, in order, score bit for bit, and position for position.
//
// The fixture includes the edge the half actually produces: a document whose only
// matching terms are in its PATH, whose position is therefore line 0 — the position a
// careless refusal (`at <= 0`) would drop first.
func TestNoRankedHitIsLostBecomingACandidate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoRankedHitIsLostBecomingACandidate")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("a.md", "the beacon and the lighthouse share a harbour signal")
	write("b.md", "a harbour without a beacon is a harbour in the dark")
	write("beacon-notes.md", "nothing in this body matches; the path is the only match")
	write("c.md", "no matching words live here at all")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain: the maintained statistics must hold the writes")

	const query = "beacon harbour"
	qterms := lexicalTokens(query)

	// The retrieval's own output, computed independently of the half: the same walk
	// the fallback path performs, streamed whole and then put in the order the SET
	// holds — the score descending, the date breaking a tie, the path last.
	//
	// The stream's arrival order is not that order and is not meant to be: it arrives
	// most-informative-term first, and the gate keeps the best of everything it is
	// offered rather than the first it is offered (search's keepBest). Asserting the
	// arrival order here is what this test did before the score decided the seats.
	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	stats, err := buildLexicalStats(projectPath, unlandedOrders)
	require.NoError(t, err)
	seats := searchSeats(t, s, "ns", "proj")
	var want []lexicalHit
	for h := range termStream(stats, qterms, recency.Range{}) {
		want = append(want, h)
	}
	sort.SliceStable(want, func(i, j int) bool {
		if want[i].Score != want[j].Score {
			return want[i].Score > want[j].Score
		}
		di, oki := document.NewFileRef(want[i].Path).Date()
		dj, okj := document.NewFileRef(want[j].Path).Date()
		if oki != okj {
			return oki
		}
		if oki && di != dj {
			return di > dj
		}
		return want[i].Path < want[j].Path
	})
	if len(want) > seats {
		want = want[:seats]
	}
	require.GreaterOrEqual(t, len(want), 3, "the fixture must retrieve several documents")

	set := termsOf(t, s, "ns", "proj", query)

	// Key for key, in the ranking's own order — nothing refused, nothing reordered.
	wantPaths := make([]string, 0, len(want))
	for _, h := range want {
		wantPaths = append(wantPaths, h.Path)
	}
	require.Equal(t, wantPaths, set.Keys(),
		"the set must hold exactly the hits the ranking produced, in its order")
	require.Contains(t, wantPaths, "beacon-notes.md",
		"the fixture must exercise the path-only match, or the line-0 edge went unmeasured")

	for _, h := range want {
		// The score, bit for bit — the candidate's relevance is the ranking's own.
		require.Equal(t, h.Score, evaluationOf(set, h.Path), "%s: the score must survive untouched", h.Path)

		// The position: nothing here can measure a document's parts, so the candidate
		// claims none — line 0, no partition, no vector — and carries the head.
		pos := positionOf(set, h.Path)
		require.Equal(t, h.Path, pos.Key(), "%s: the candidate names its own document", h.Path)
		require.Zero(t, pos.Span().StartLine,
			"%s: no embedder, so no part answers and no position is claimed", h.Path)
		require.False(t, pos.Resolved(), "%s: the half has no partition to resolve against", h.Path)
		require.Nil(t, pos.Vector(), "%s: BM25 determines no vector and the candidate claims none", h.Path)
		require.NotEmpty(t, pos.Text(), "%s: the candidate carries the words it points at", h.Path)
	}

	// The path-only match is IN the set, at line 0 like the rest, and it is the case a
	// careless refusal would drop.
	require.Zero(t, positionOf(set, "beacon-notes.md").Span().StartLine,
		"a document matched only by its path positions at line 0 — the honest answer, not a refusal")
}

// TestSemanticHalfRelevanceIsTheScansOwnSimilarity is the assertion that licenses the
// gate computing the cosine rather than being handed one.
//
// The meaning retrieval hands the gate a CHUNK and no number; the evaluation is
// computed there, from the question and that chunk, so there is no way for a retrieval
// to assert a similarity nothing measured. That is only a restructuring if the two
// numbers are the same number — and they are, exactly: the scan returns a path's
// best-chunk similarity and the retrieval hands over
// that same chunk's vector, and the two cosine loops accumulate the same products in
// the same order over the same operands.
//
// require.Equal on float64 is deliberate. A delta would pass while the two drifted,
// and drift is the thing being ruled out: the claim in the report is that no ordering
// and no similarity a caller sees changed, and an approximate equality would not
// support it.
func TestSemanticHalfRelevanceIsTheScansOwnSimilarity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSemanticHalfRelevanceIsTheScansOwnSimilarity")()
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
		chunks := make([]document.Chunk, 3)
		for c := range chunks {
			// Awkward on purpose: components of differing magnitude and sign, so a
			// summation order that differed anywhere would show up in the low bits.
			v := make([]float64, dims)
			for d := range v {
				v[d] = query[d]*float64(c+1)*0.37 + float64(d-i)*0.019 - 0.4
			}
			chunks[c] = mustStoredChunk(t, path, c, document.Span{StartLine: c * 10, EndLine: c*10 + 9}, v)
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)

	seats := searchSeats(t, s, "ns", "proj")
	sem, err := s.vectorSearchChunks(st, queryEmbeddingFor(t, query))
	require.NoError(t, err)
	if len(sem) > seats {
		sem = sem[:seats]
	}
	require.NotEmpty(t, sem, "the fixture must produce a meaning retrieval to compare")

	for _, r := range sem {
		// What the retrieval hands the gate for this path, and what the gate would
		// compute from it.
		v := s.chunkVecsForPath(st, r.Path, queryEmbeddingFor(t, query), document.Chunk{})
		require.True(t, v.Found, "%s", r.Path)
		got, cerr := document.Cosine(queryEmbeddingFor(t, query), v.BestChunk)
		require.NoError(t, cerr)
		require.Equal(t, r.Similarity, got,
			"%s: the cosine the gate computes must be the scan's own, bit for bit", r.Path)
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
	defer testspan.Open(t, testspan.Assert, "TestSemanticCandidateNamesTheChunkThatScoredIt")()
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
		chunks := make([]document.Chunk, 3)
		for c := range chunks {
			v := []float64{0.2, 1, 0, 0}
			if c == best {
				v = []float64{0.9, 0.1, 0, 0}
			}
			chunks[c] = mustStoredChunk(t, path, c, document.Span{StartLine: c * 10, EndLine: c*10 + 9}, v)
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)

	// The retrieval, driven through the derivation that runs it: ToCvec embeds the
	// question and asks the corpus for its meanings, and the corpus remembers what it
	// retrieved.
	q, corpus := askProject(t, s, "ns", "proj", "beacon", 0)
	fused, _, err := q.ToCvec(ctx)
	require.NoError(t, err)
	require.Len(t, corpus.meaning, 6, "every file clears the floor on this fixture")
	require.Equal(t, 6, fused.Len())

	got := map[string]int{}
	for cd := range fused.All() {
		got[cd.Key()] = cd.Chunk().Part().Ordinal()
	}
	require.Equal(t, wantOrdinal, got,
		"each candidate must name the chunk whose vector scored its file")

	// And the ordinal agrees with the span the retrieval recorded, which is the other
	// thing that would silently disagree if the chunk were taken from anywhere else.
	for path, r := range corpus.meaning {
		require.Equal(t, wantOrdinal[path]*10, r.At.Span().StartLine, "%s", path)
	}
}

// TestATermCandidatePointsAtThePartThatAnswers is what
// TestATermCandidatesPositionIsInThePartItsTermsAreIn became.
//
// The claim it pinned was that a term candidate's position lands in the section holding
// the query's terms, and that the stored part containing that position is that section.
// The first half is now FALSE ON PURPOSE, and it is the 2026-08-08 decision made visible
// at the candidate rather than applied to it afterwards: a term's position is where the
// WORD is, not where the ANSWER is (22b910f measured a judgement being shown a
// document's title while the sentence it answered with sat at line 36). So the term
// retrieval points at the part the document's own vectors say is closest to the
// question, and the term's own line has no reader left.
//
// The fixture makes the two disagree deliberately. Each document puts the query's terms
// in a different, known section, and the BEST-scoring part is a different, known section
// again — so a candidate that pointed at the terms' section, at a fixed part, at the
// first or at the last all fail. The spans come from chunking.SplitHeadings over the
// same body the fixture wrote, which is what the embedder stores in production;
// hand-written spans would have been a second opinion about where the sections are.
func TestATermCandidatePointsAtThePartThatAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATermCandidatePointsAtThePartThatAnswers")()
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

	termsOrdinal := map[string]int{}
	wantOrdinal := map[string]int{}
	bodies := map[string]string{}
	for i := 0; i < 6; i++ {
		path := fmt.Sprintf("doc%d.md", i)
		where := i % 3
		bodies[path] = bodyOf(where)
		_, err := s.Write(ctx, "sess", "ns", "proj", path, bodies[path], nil)
		require.NoError(t, err)
		termsOrdinal[path] = where
		// The part that ANSWERS is never the part the terms are in.
		wantOrdinal[path] = (where + 1) % 3
	}

	const dims = 4
	query := []float64{1, 0, 0, 0}
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{"beacon harbour": query}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	parts := map[string][]chunking.Chunk{}
	for path, body := range bodies {
		split := chunking.SplitHeadings(body)
		require.Len(t, split, 3, "%s: the fixture is three heading sections", path)
		parts[path] = split
		chunks := make([]document.Chunk, len(split))
		for c, ch := range split {
			// Every part points the same way as the query; what separates them is how
			// far off-axis they lean, so exactly one has the highest cosine and it is
			// the section the terms are NOT in.
			v := []float64{1, 1, 0, 0}
			if c == wantOrdinal[path] {
				v[1] = 0
			}
			chunks[c] = mustStoredChunk(t, path, ch.Ordinal, document.Span{
				StartLine: ch.StartLine,
				EndLine:   ch.EndLine,
				StartByte: ch.StartByte,
				EndByte:   ch.EndByte,
			}, v)
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)

	lexHalf := termsOf(t, s, "ns", "proj", "beacon harbour")
	require.Equal(t, 6, lexHalf.Len(), "every document is ranked; the fixture measures all of them")

	got := map[string]int{}
	for cd := range lexHalf.All() {
		at := cd.Chunk()
		require.True(t, at.Resolved(), "%s: the retrieval named a part", cd.Key())
		want := parts[cd.Key()][wantOrdinal[cd.Key()]]
		require.Equal(t, want.StartLine, at.Span().StartLine,
			"%s: the candidate's position is the answering part's own start", cd.Key())
		require.NotEqual(t, parts[cd.Key()][termsOrdinal[cd.Key()]].StartLine, at.Span().StartLine,
			"%s: and deliberately not the section the terms are in", cd.Key())
		require.Contains(t, at.Text(), filler,
			"%s: the candidate carries the words of the part it points at", cd.Key())
		got[cd.Key()] = at.Part().Ordinal()
	}
	require.Equal(t, wantOrdinal, got,
		"each candidate must name the part its document's own vectors say answers the question")
}

// TestNoEmbeddingPathClaimsNoPosition is the other half: with no embedder there is no
// partition, so nothing can say which part of a document answers, and the candidate
// claims no position at all.
//
// It carries the document's HEAD, which is what a document with no determined passage
// has to show, and the offset a lexical hit reports stays 0 with a nil ChunkOffset —
// what "no position was determined" has always meant here. What it does NOT do is
// report the line the query's terms are on: that is where the word is, not where the
// answer is, and inventing a position out of it would be a claim nothing measured.
func TestNoEmbeddingPathClaimsNoPosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoEmbeddingPathClaimsNoPosition")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("doc%d.md", i),
			"# title\n\nfiller line\n\n# body\n\nthe beacon was rebuilt, and the harbour with it\n", nil)
		require.NoError(t, err)
	}
	require.False(t, s.VectorConfigured())

	half := termsOf(t, s, "ns", "proj", "beacon harbour")
	require.Positive(t, half.Len())
	for cd := range half.All() {
		require.Zero(t, cd.Chunk().Span().StartLine, "%s: no part answers, so no position", cd.Key())
		require.False(t, cd.Chunk().Resolved(), "%s: there is no partition at all", cd.Key())
		require.Contains(t, cd.Chunk().Text(), "# title", "%s: it carries the head", cd.Key())
	}

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10, "", "")
	require.NoError(t, err)
	lexical := 0
	for _, m := range res.Matches {
		if m.Match == "lexical" {
			lexical++
			assert.Equal(t, 0, m.Offset, "%s: the reported offset is unchanged", m.Path)
			assert.Nil(t, m.ChunkOffset, "%s", m.Path)
		}
	}
	// The fixture does NOT drain the WAL, deliberately: this search runs in the window
	// between the writes and their commits landing, which is where a document's
	// ordering key moves under the retrieval. If a document goes missing here it is
	// that window, and the evidence is captured rather than left to be guessed at —
	// this is how the stale-key drop was found (index.LexPostingsAt).
	if lexical != 3 {
		ix := s.indexForRead("ns", "proj")
		for i := 0; i < 3; i++ {
			path := fmt.Sprintf("doc%d.md", i)
			ord, had := ix.LexOrderOf(path)
			t.Logf("EVIDENCE %s storedOrder=%q had=%v", path, ord, had)
		}
		for _, m := range res.Matches {
			t.Logf("EVIDENCE answer path=%s match=%s lexical=%v", m.Path, m.Match, m.Lexical)
		}
		t.Logf("EVIDENCE seated=%d keys=%v", half.Len(), half.Keys())
		if src := s.termSourceFor("ns", "proj", lexicalTokens("beacon harbour")); src != nil {
			for h := range termStream(src, lexicalTokens("beacon harbour"), recency.Range{}) {
				t.Logf("EVIDENCE stream %s %f", h.Path, h.Score)
			}
		}
	}
	require.Equal(t, 3, lexical, "all three reach the caller as lexical additions")
}
