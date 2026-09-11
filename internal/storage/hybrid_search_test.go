package storage

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"time"
)

// scriptedEmbedder returns a caller-specified vector per exact input text (default
// = zero vector, orthogonal to everything), so a test controls cosine similarity
// exactly. Used for the QUERY embedding; document vectors are Put directly.
type scriptedEmbedder struct {
	mu    sync.Mutex
	dims  int
	vec   map[string][]float64
	calls int
}

func (e *scriptedEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	v, ok := e.vec[text]
	if !ok {
		// An unscripted text used to embed to the zero vector; the constructor
		// refuses that, which reaches the search as an embed error — the same
		// degrade the unusable query always produced, decided one layer earlier.
		v = make([]float64, e.dims)
	}
	return vector.New(v)
}

func (e *scriptedEmbedder) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// TestSearchFilesHybrid is the core two-axis proof: exact provenance + a real
// cosine per result (incl. exact matches, never a fake 1.0), a low-similarity
// exact match staying visible, a not-yet-embedded exact hit with nil similarity,
// the semantic floor excluding off-topic files, and the similarity-desc ordering.
func TestSearchFilesHybrid(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybrid")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	write := func(path, content string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	// Query "beacon" → qv = [1,0,0,0].
	write("high.md", "beacon is the very topic here")            // exact + cos 1.0
	write("lowexact.md", "utterly unrelated wording but beacon") // exact + cos 0.0
	write("semantic.md", "conceptually the same theme entirely") // semantic only (no substring)
	write("offtopic.md", "nothing whatsoever to do with it")     // neither
	write("notembedded.md", "beacon shows up but is unindexed")  // exact, no vector stored

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	// Populate document vectors directly (no worker), controlling cosine vs qv.
	// One chunk per file so best-chunk == the file's single vector.
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	// The span covers the whole document, in BOTH units, because these fixtures stand
	// in for what the embedder would have stored: each file is one line, so the single
	// chunk is lines [0,1) and bytes [0,len). A record with a line span and no byte
	// span is not a record the splitter can produce, and the resolution would find no
	// part containing any offset.
	putVec := func(path, content string, v []float64) {
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0, document.Span{
				StartLine: 0, EndLine: 1, StartByte: 0, EndByte: len(content),
			}, v)}))
	}
	putVec("high.md", "beacon is the very topic here", []float64{1, 0, 0, 0})            // cos 1.0
	putVec("lowexact.md", "utterly unrelated wording but beacon", []float64{0, 0, 0, 1}) // cos 0.0
	putVec("semantic.md", "conceptually the same theme entirely", []float64{1, 0, 0, 0}) // cos 1.0
	putVec("offtopic.md", "nothing whatsoever to do with it", []float64{0, 0, 0, 1})     // cos 0.0
	// notembedded.md: intentionally no chunks.
	s.concludeVectorPass("ns", "proj", 0, 0) // vectors populated directly; mark ready

	// semantic.md and notembedded.md tie on the fused score, and NEITHER carries a date
	// in its name — so the rule's second step decides between them, from the record.
	// The fixture settles that rather than letting the walworker's timing settle it:
	// without this the two would be ordered by whichever landed in the later second,
	// which is not a property of anything this test is about.
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	landedAt(t, s, "notembedded.md", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	landedAt(t, s, "semantic.md", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded)
	assert.Equal(t, 1, emb.callCount(), "the query must be embedded exactly once")

	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}

	// Provenance labels.
	assert.Equal(t, "both", byPath["high.md"].Match, "exact AND a top semantic hit")
	assert.Equal(t, "exact", byPath["lowexact.md"].Match)
	assert.Equal(t, "exact", byPath["notembedded.md"].Match)
	assert.Equal(t, "semantic", byPath["semantic.md"].Match)
	assert.NotContains(t, byPath, "offtopic.md", "below the semantic floor and not an exact match")

	// Two-axis: a low-similarity exact match is visible and distinguishable from an
	// on-topic hit — an exact match is NEVER given a fake 1.0.
	require.NotNil(t, byPath["lowexact.md"].Similarity)
	assert.InDelta(t, 0.0, *byPath["lowexact.md"].Similarity, 1e-9)
	require.NotNil(t, byPath["high.md"].Similarity)
	assert.InDelta(t, 1.0, *byPath["high.md"].Similarity, 1e-9)

	// Not-yet-embedded exact hit: similarity absent (nil), never a genuine 0.0.
	assert.Nil(t, byPath["notembedded.md"].Similarity)

	// Term-level scoring is the THIRD signal: every file containing "beacon" now
	// carries a BM25 score, and the one that does not carries none.
	require.NotNil(t, byPath["high.md"].Lexical)
	require.NotNil(t, byPath["lowexact.md"].Lexical)
	require.NotNil(t, byPath["notembedded.md"].Lexical)
	assert.Nil(t, byPath["semantic.md"].Lexical, "no query term occurs in it")

	// Ordering is now RRF over the similarity ranking and the lexical ranking, and
	// that CHANGES this case deliberately: lowexact.md — which contains the term but
	// is semantically unrelated — moves ahead of semantic.md, which is on-topic but
	// contains no query term. Two signals agreeing beats one signal alone. That is
	// the trade term-level scoring exists to make, and it is what took the answering
	// document in the 2026-08-04 measurement from 2 of 13 phrasings into the result
	// list to 8. The two-axis principle is unaffected: every entry still carries its
	// own provenance and its own true (possibly 0.0) similarity, so a caller can
	// still tell "contains the word" from "is about the subject".
	require.Len(t, res.Matches, 4)
	paths := []string{res.Matches[0].Path, res.Matches[1].Path, res.Matches[2].Path, res.Matches[3].Path}
	assert.Equal(t, []string{"high.md", "lowexact.md", "semantic.md", "notembedded.md"}, paths,
		"high.md leads on both signals; lowexact.md scores on both (a 0.0 cosine is "+
			"still a rank) and so precedes the single-signal entries; the last two tie on "+
			"the fused score and neither names a date, so the RECORD orders them and "+
			"semantic.md landed later; nothing is dropped")
}

// TestSearchFilesHybrid_DegradesWhenNotConfigured: no classifier → exact-only,
// Degraded=true, a notice, and no similarity — never an error.
func TestSearchFilesHybrid_DegradesWhenNotConfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybrid_DegradesWhenNotConfigured")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Equal(t, "a.md", res.Matches[0].Path)
	assert.Nil(t, res.Matches[0].Similarity)
}

// TestSearchFilesHybrid_DegradesWhenEmbedFails: backend down (embed errors) →
// exact matches with Degraded=true, not an error and not empty.
func TestSearchFilesHybrid_DegradesWhenEmbedFails(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybrid_DegradesWhenEmbedFails")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	emb := newFakeEmbedder(4)
	emb.failAll = true
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Nil(t, res.Matches[0].Similarity)
}

// TestSearchMatch_JSON pins the additive, backward-compatible serialization: the
// exact-mode shape is unchanged, and Similarity as *float64 distinguishes "no
// vector" (absent) from a genuine 0.0 cosine (present).
func TestSearchMatch_JSON(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchMatch_JSON")()
	b, err := json.Marshal(SearchMatch{Path: "a.md", Snippet: "x", Offset: 3})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","snippet":"x","offset":3}`, string(b))

	b, err = json.Marshal(SearchMatch{Path: "a.md"})
	require.NoError(t, err)
	assert.Equal(t, `{"path":"a.md"}`, string(b), "filename-only: omitempty drops snippet/offset and the new fields")

	zero := 0.0
	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "exact", Similarity: &zero})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","match":"exact","similarity":0}`, string(b), "a genuine 0.0 cosine is present, not dropped")

	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "exact"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","match":"exact"}`, string(b), "nil similarity is absent")

	// window_offset (2026-09-02): present-and-zero for a part embedded whole, absent —
	// not 0 — for a row nothing measured, on exactly chunk_offset's terms.
	zeroOff := 0
	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "semantic", ChunkOffset: &zeroOff, WindowOffset: &zeroOff})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","match":"semantic","chunk_offset":0,"window_offset":0}`, string(b),
		"a one-window part carries window_offset 0 on the wire")
	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "lexical"})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "window_offset", "nil window offset is absent")
}

// TestSearchFilesHybrid_AnEmptyAnswerStatesItself is clause-search-empty-hybrid
// (2026-09-09): both derivations ran, neither returned a row, and the answer says so.
//
// `exact` has carried an empty-answer notice since 2026-07-26. Hybrid carried none, because
// until the not-found predicate was deleted an empty hybrid answer was the case a rule in
// the librarian stood in for. It is a state this door produces, and the door is what knows
// it.
func TestSearchFilesHybrid_AnEmptyAnswerStatesItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybrid_AnEmptyAnswerStatesItself")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const body = "beacon is the very topic here"
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", body, nil)
	require.NoError(t, err)

	// The query embeds to the OPPOSITE of the one stored document, so the meaning half
	// has nothing to return under any band; and its word occurs in no document, so the
	// term half and the substring walk have nothing either.
	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"qzzwx": {-1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, verr := s.vectorFor("ns", "proj")
	require.NoError(t, verr)
	require.NoError(t, st.PutFileChunks("a.md", []byte("a.md"),
		[]document.Chunk{mustStoredChunk(t, "a.md", 0, document.Span{
			StartLine: 0, EndLine: 1, StartByte: 0, EndByte: len(body),
		}, []float64{1, 0, 0, 0})}))
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "qzzwx", "content", 10, "", "")
	require.NoError(t, err)
	require.Empty(t, res.Matches, "the fixture must produce an EMPTY answer, or this measures nothing")
	require.False(t, res.Degraded, "both derivations ran")
	assert.Equal(t, "No document contains all of the query's words, and none resembled the "+
		"query closely enough to return.", res.Notice)
}

// TestSearchFilesHybrid_ADegradedEmptyAnswerKeepsTheDegradeSentence is the other half of the
// clause, and the reason the notice is conditional. A degraded answer is empty because a
// HALF DID NOT RUN; telling that caller "nothing resembled it" would be false.
func TestSearchFilesHybrid_ADegradedEmptyAnswerKeepsTheDegradeSentence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHybrid_ADegradedEmptyAnswerKeepsTheDegradeSentence")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "qzzwx", "content", 10, "", "")
	require.NoError(t, err)
	require.Empty(t, res.Matches)
	require.True(t, res.Degraded, "no embedder is configured, so the meaning half did not run")
	assert.Equal(t, "Semantic search is not configured; returning exact and term matches only.",
		res.Notice)
	assert.NotContains(t, res.Notice, "resembled")
}
