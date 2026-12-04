package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The rest of the path, pinned as it is WIRED (2026-08-22 "every stage is used").
//
// Same shape as the four pins in rows_pins_test.go and for the same reason: a corpus is
// put in front of the DOOR, a question is asked through it, and the rows are the verdict.
// Nothing here calls a retrieval, a stage or a seat, because a test that calls the thing
// cannot observe whether the shipped path calls it.
//
// Each pin states the corpus it is over, what makes the document it is about reachable by
// ONE derivation and no other, and the break — a change to the WIRING, quoted in the
// pin's own doc — that makes it fail.

// stagePinDims is the fixture's embedding width. Small, because nothing here measures a
// distance that needs room: the meaning half's job in these pins is to return a document
// or to return none.
const stagePinDims = 8

// stagePinQuery is two words, and no document in the fixture puts them next to each
// other — so the substring walk finds nothing, and a document that reaches the rows
// reached them through a RANKED half.
const stagePinQuery = "beacon harbour"

// stagePinCorpus is the corpus §2a and §2b are about.
//
//	terms-only.md    carries both query words, never adjacent, and has NO stored vector.
//	                 The meaning retrieval cannot return it and the walk cannot find it.
//	meaning-only.md  carries neither query word and no query phrase, and is indexed close
//	                 to the question. The term retrieval cannot return it.
//	filler-*.md      indexed further away, carrying neither query word: the meaning half
//	                 has something to rank besides the one document each pin is about.
func stagePinCorpus(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: stagePinDims, vec: map[string][]float64{
		stagePinQuery: pinConeVec(stagePinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: stagePinDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	write := func(path, body string) {
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)
	}
	index := func(path string, c float64, axis int) {
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0,
				document.Span{StartLine: 0, EndLine: 1}, pinConeVec(stagePinDims, axis, c))}))
	}
	write("terms-only.md", "beacon after beacon, and the harbour, and the harbour again")
	write("meaning-only.md", "the light above the anchorage is kindled each evening")
	write("filler-a.md", "an unrelated note about the quarry road")
	write("filler-b.md", "another unrelated note, about the mill")
	index("meaning-only.md", 0.95, 2)
	index("filler-a.md", 0.70, 3)
	index("filler-b.md", 0.60, 4)
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// stagePinRow is the answer's row for a path, and whether the answer has one.
func stagePinRow(res HybridSearchResult, path string) (search.Match, bool) {
	for _, m := range res.Matches {
		if m.Path == path {
			return m, true
		}
	}
	return search.Match{}, false
}

// TestADocumentThatAnswersOnlyByItsWordsIsInTheRows is §2a.
//
// # What already covers this
//
// TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer (§1b) holds a document only the
// term half retrieves — only-terms.md — and asserts it is in the rows, so a term half
// that stopped being reached would fail it too. What it establishes is about the FUSION:
// its corpus, its assertions and its break are all about RRF receiving two halves, and
// the term half is there as one of RRF's arguments. What it does not establish is the
// term half on its own terms — that a document whose ONLY claim on the question is that
// it carries the words reaches a reader, with the number that instrument measured and
// with the provenance that says which retrieval found it. That is this.
//
// BREAK AND RESTORE (2026-08-22 §2a): with projectCorpus.Terms returning the empty stream
// — the wiring that reaches the term instrument removed, the rest of the path untouched —
// the document is not in the answer at all:
//
//	--- FAIL: TestADocumentThatAnswersOnlyByItsWordsIsInTheRows
//	    Error: Should be true
//	    Messages: terms-only.md carries both query words and is in the rows
func TestADocumentThatAnswersOnlyByItsWordsIsInTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentThatAnswersOnlyByItsWordsIsInTheRows")()
	s := stagePinCorpus(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", stagePinQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")

	row, found := stagePinRow(res, "terms-only.md")
	require.True(t, found, "terms-only.md carries both query words and is in the rows")
	require.Equal(t, "lexical", row.Match,
		"the term retrieval is what found it: no phrase of the question occurs in it and "+
			"it has no stored vector for the meaning retrieval to have scored")
	require.NotNil(t, row.Lexical, "and the row carries what that instrument measured")
	require.Greater(t, *row.Lexical, 0.0)
}

// TestADocumentThatAnswersOnlyByMeaningIsInTheRows is §2b.
//
// # What already covers this
//
// The same §1b pin holds only-meaning.md for the same reason, and the same distinction
// applies: there it is one of RRF's two arguments. TestSearchFilesHybrid asserts a real
// cosine per row and the floor excluding off-topic files, which is about the NUMBER a row
// carries rather than about the half being reached. What neither says is that a document
// with no lexical claim at all on the question — not one query term, not one query phrase
// — reaches a reader because something measured what it MEANS, and that the row says so.
//
// # The degraded path is the same shape and is a different case
//
// A store with no embedder returns exactly this document's absence, and it must never be
// confused with the meaning half not being reached. The two are told apart by the door's
// own field: a degrade SAYS it is one. So this pin asserts Degraded is false before it
// asserts anything about rows, and the case where it is true is
// TestSearchFilesHybrid_DegradesWithoutEmbedder's.
//
// BREAK AND RESTORE (2026-08-22 §2b): with projectCorpus.Meanings returning an empty
// stream — the cosine retrieval's wiring removed, the embedder still configured, so the
// door still reports a live route —
//
//	--- FAIL: TestADocumentThatAnswersOnlyByMeaningIsInTheRows
//	    Error: Should be true
//	    Messages: meaning-only.md shares no word with the question and is in the rows
func TestADocumentThatAnswersOnlyByMeaningIsInTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentThatAnswersOnlyByMeaningIsInTheRows")()
	s := stagePinCorpus(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", stagePinQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded,
		"a degrade is the OTHER case: this pin is about the half not being reached")

	row, found := stagePinRow(res, "meaning-only.md")
	require.True(t, found, "meaning-only.md shares no word with the question and is in the rows")
	require.Equal(t, "semantic", row.Match, "the meaning retrieval is what found it")
	require.NotNil(t, row.Similarity, "and the row carries the cosine that retrieval measured")
	require.InDelta(t, 0.95, *row.Similarity, 1e-9)
	require.Nil(t, row.Lexical,
		"no query term occurs in it, so the term instrument measured nothing — which is "+
			"not a score of zero")
}

// stageWalkQuery is a PREFIX of a word the document contains, so the two retrievals
// disagree about it by construction: the walk asks whether the bytes are there and they
// are, while the term table holds "lanternwicks" and is asked for "lanternwick", which is
// a different term and matches no posting.
const stageWalkQuery = "lanternwick"

// TestADocumentOnlyTheWalkCanFindIsInTheRows is §2c, and it is the case e18b6d7 broke: a
// document findable by substring and by nothing else must reach the answer.
//
// # What already covers this
//
// TestTheLimitDoesNotBoundTheSubstringHalf and TestACutAnswerSaysItWasCut both drive the
// walk through the door, so a walk that yielded nothing would fail them — but every
// document in both fixtures also carries the query as a TERM, so neither can tell the
// walk being reached from the term half being reached. TestSearchFilesHybrid holds an
// exact hit with a nil similarity ("a not-yet-embedded exact hit"), which is about what a
// row carries and not about which derivation found it. What none of them holds is a
// document that NO other derivation can return.
//
// BREAK AND RESTORE (2026-08-22 §2c): with FSGitStorage.walkMatches returning an empty
// stream — the walk's wiring removed, the walk itself untouched —
//
//	--- FAIL: TestADocumentOnlyTheWalkCanFindIsInTheRows
//	    Error: Should be true
//	    Messages: the question is a literal substring of walk-only.md, and nothing else
//	              in the path can return it
func TestADocumentOnlyTheWalkCanFindIsInTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentOnlyTheWalkCanFindIsInTheRows")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: stagePinDims, vec: map[string][]float64{
		stageWalkQuery: pinConeVec(stagePinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: stagePinDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	write := func(path, body string) {
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)
	}
	// The document the pin is about: never indexed, and its only word containing the
	// question contains MORE than the question, so the term table cannot answer for it.
	write("walk-only.md", "the lanternwicks were trimmed at dusk")
	write("filler-a.md", "an unrelated note about the quarry road")
	write("filler-b.md", "another unrelated note, about the mill")
	for _, p := range []string{"filler-a.md", "filler-b.md"} {
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0,
				document.Span{StartLine: 0, EndLine: 1}, pinConeVec(stagePinDims, 2, 0.8))}))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", stageWalkQuery, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")

	row, found := stagePinRow(res, "walk-only.md")
	require.True(t, found,
		"the question is a literal substring of walk-only.md, and nothing else in the "+
			"path can return it")
	require.Equal(t, "exact", row.Match, "the substring walk is what found it")
	// The two guards that make "and nothing else could have" a fact about this run
	// rather than a claim about the fixture.
	require.Nil(t, row.Lexical,
		"the term table holds 'lanternwicks' and was asked for 'lanternwick': no posting, "+
			"so nothing was measured")
	require.Nil(t, row.Similarity,
		"and it has no stored part, so no cosine was measurable either")
}

// stageLimitQuery is one word. Every document that carries it as a TERM carries it as a
// literal substring too, which is what makes the two halves of §2e separable: the
// documents that carry the word are the walk's and are exempt, and the additions can only
// come from the meaning half.
const stageLimitQuery = "lantern"

// TestTheAnswerStopsAtTheLimitAndTheWalkIsExemptFromIt is §2e, both halves in one pin
// because they are one rule about what the answer RECEIVES.
//
// # What already covers this
//
// TestAnAnswerThatStoppedAtItsLimitSaysSo holds the first half — three additions offered
// of forty matching documents, and the answer SAYS it stopped — and
// TestTheLimitDoesNotBoundTheSubstringHalf holds the second, twelve substring matches
// offered against a limit of two. Both are at R and both are real. What neither holds is
// the two together: in the first fixture no document is exempt, in the second every
// document is, so neither can fail if the answer ever stopped distinguishing them. This
// corpus has both kinds at once, which is also the only shape in which the break below is
// visible.
//
// # The break, and why it is this one
//
// `limit` is applied LAST, to what the ordering produced (C.arranged). Applying it first
// — to the set, before anything is ordered or classified — is what fdecb33 did, and it is
// not a different order of two independent steps: the exemption is decided per candidate
// while the answer decides what it holds, so a cut that runs before that decision cannot
// know which candidates it may not cut.
//
// BREAK AND RESTORE (2026-08-22 §2e): with `c.items = c.items[:limit]` spliced into the
// head of C.arranged — the limit applied to the set before C.places and orderByRanking
// run —
//
//	--- FAIL: TestTheAnswerStopsAtTheLimitAndTheWalkIsExemptFromIt/every_substring_match_is_offered
//	    Error: Not equal: expected: 12 actual: 2
//	    Messages: a substring match is offered whatever the limit is
//	--- FAIL: .../the_additions_stop_at_the_limit   Not equal: expected: 3 actual: 1
//	--- FAIL: .../and_the_answer_says_it_stopped    Should be true
func TestTheAnswerStopsAtTheLimitAndTheWalkIsExemptFromIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswerStopsAtTheLimitAndTheWalkIsExemptFromIt")()
	const (
		walked    = 12
		additions = 8
		limit     = 3
	)
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: stagePinDims, vec: map[string][]float64{
		stageLimitQuery: pinConeVec(stagePinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: stagePinDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	// The exempt half: the query is a literal substring of every one of these, and none
	// of them is indexed, so the walk is the only thing that returns them.
	for i := 0; i < walked; i++ {
		_, werr := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("has-%02d.md", i),
			"the lantern hangs quietly in the hall", nil)
		require.NoError(t, werr)
	}
	// The additions: no query term, no query phrase, indexed close to the question.
	for i := 0; i < additions; i++ {
		p := fmt.Sprintf("near-%02d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", p, "a light left burning in the hall", nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(stagePinDims, 2, 0.95-0.01*float64(i)))}))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", stageLimitQuery, "content", limit, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")

	var exempt, added int
	for _, m := range res.Matches {
		switch m.Match {
		case "exact", "both":
			exempt++
		default:
			added++
		}
	}
	t.Run("every substring match is offered", func(t *testing.T) {
		require.Equal(t, walked, exempt,
			"a substring match is offered whatever the limit is "+
				"(docs/contracts/mcp-v1.md#clause-search-superset)")
	})
	t.Run("the additions stop at the limit", func(t *testing.T) {
		require.Equal(t, limit, added,
			"%d documents were ranked and the caller asked for %d of them", additions, limit)
	})
	t.Run("and the answer says it stopped", func(t *testing.T) {
		require.True(t, res.Truncated,
			"more was ranked than the answer offers, which is what the mark is for")
	})
}

// The corpus §2f is about: four documents with identical content, so BM25 measures them
// alike and the ORDER at R is decided by the one thing left — the corpus's own order over
// two documents, which is the rule's two steps.
//
//	2027-01-01-later.md    its NAME carries a day, and that day is the newest. Step 1
//	                       answers and the record is never asked.
//	2026-06-01-zulu.md     the same day in its name as alpha, and it LANDED later.
//	2026-06-01-alpha.md    the same day in its name as zulu, and it landed earlier.
//	                       Step 1 cannot separate this pair; step 2 does, and its answer
//	                       CONTRADICTS the key order (alpha sorts before zulu by name),
//	                       so an ordering that fell through to the key is visible.
//	undated-note-a-b.md    its name carries no day at all, and the record places it
//	                       before everything. It is deliberately the OLDEST rather than
//	                       the newest: a document nothing can place sorts FIRST (recency's
//	                       unlanded position), so a fixture whose undated document is
//	                       newest cannot tell "the record placed it" from "nothing could".
//
// All four names have the same number of letter-or-digit RUNS, and that is load-bearing
// rather than tidy: BM25's length normalisation counts a document as its path's runs plus
// its text's (storage.lexicalLength), so a name with one run fewer scores HIGHER on the
// same words, the scores stop tying, and the date is never asked.
const (
	stageDateLater   = "2027-01-01-later.md"
	stageDateZulu    = "2026-06-01-zulu.md"
	stageDateAlpha   = "2026-06-01-alpha.md"
	stageDateUndated = "undated-note-a-b.md"
)

// TestTheRowsAreInTheCorpusOwnOrderWhereTheScoreCannotSeparate is §2f.
//
// # What already covers this
//
// TestStepTwoRunsOnlyWhereTheNameCannotAnswer counts how often step 2 RUNS — a dated
// corpus never reaches the record, a same-day corpus does — which is what the rule COSTS
// and says nothing about what it decides. TestAnUnlandedDocumentSortsFirst and
// TestTheRangeBoundsThePostingsWalk both read the order off termStream directly, which is
// the postings' key order rather than the answer's: the set that reaches a reader is
// re-ordered by the gate (C.ranksAbove), which asks Corpus.Compare. TestTheRuleAnswersTheNameFirst
// pins the rule at the one function, with no search around it. So the rule is well covered
// as a rule and as a cost; what is not covered is that the ANSWER's rows come out in its
// order.
//
// BREAK AND RESTORE (2026-08-22 §2f): with FSGitStorage.resolve's landed lookup made to
// answer nothing — the record's wiring into the rule removed, so only a name can place a
// document — both steps of the rule fail at once:
//
//	--- FAIL: .../the_same-day_pair_is_ordered_by_the_instant_it_landed
//	    Error: Not equal:
//	      expected: []string{"2027-01-01-later.md", "2026-06-01-zulu.md",
//	                         "2026-06-01-alpha.md", "undated-note-a-b.md"}
//	      actual:   []string{"undated-note-a-b.md", "2027-01-01-later.md",
//	                         "2026-06-01-alpha.md", "2026-06-01-zulu.md"}
//
// All three assertions go, and each names the half of the rule that went with it: the
// pair falls back to the KEY (alpha before zulu, the opposite of the instants), the
// undated document becomes UNLANDED and so sorts first rather than last, and the one a
// step-1 answer placed is no longer at the head.
func TestTheRowsAreInTheCorpusOwnOrderWhereTheScoreCannotSeparate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRowsAreInTheCorpusOwnOrderWhereTheScoreCannotSeparate")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: stagePinDims, vec: map[string][]float64{
		"beacon": pinConeVec(stagePinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: stagePinDims})
	_, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	// Identical bytes, so the term instrument cannot separate them and the date is the
	// whole of what is left.
	const text = "the beacon is mentioned here and nothing else is"
	for _, p := range []string{stageDateLater, stageDateZulu, stageDateAlpha, stageDateUndated} {
		_, werr := s.Write(ctx, "sess", "ns", "proj", p, text, nil)
		require.NoError(t, werr)
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	markComplete(t, s)
	landedAt(t, s, stageDateLater, time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC))
	landedAt(t, s, stageDateAlpha, time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))
	landedAt(t, s, stageDateZulu, time.Date(2026, 6, 1, 18, 0, 0, 0, time.UTC))
	landedAt(t, s, stageDateUndated, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 50, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")
	rows := pinRows(res)

	t.Run("the same-day pair is ordered by the instant it landed", func(t *testing.T) {
		require.Equal(t, []string{stageDateLater, stageDateZulu, stageDateAlpha, stageDateUndated}, rows)
		// Said as the thing it is, so a future reader of a failure knows which fact
		// broke: the pair's order is the OPPOSITE of their names' order.
		require.Less(t, stageDateAlpha, stageDateZulu,
			"guard: alpha sorts before zulu by key, so the order above is not the key's")
	})
	t.Run("a document its name cannot place is placed by the record", func(t *testing.T) {
		require.Equal(t, stageDateUndated, rows[len(rows)-1],
			"the record puts it before every other document here — and a document "+
				"NOTHING could place would sort first instead")
	})
	t.Run("and the day in a name still decides where a name can answer", func(t *testing.T) {
		require.Equal(t, stageDateLater, rows[0],
			"it landed in 2021 and is named 2027: step 1 answers, and the record is "+
				"never asked for it")
	})
}

// stageBulkText is what every document in the two corpora below contains, and it carries
// the query as a literal phrase — so every one of them is a substring match, and the only
// thing that can bound how many of them the answer holds is the substring derivation's
// own seats.
const (
	stageBulkText  = "the beacon is mentioned here and nothing else is"
	stageBulkQuery = "beacon is mentioned"
)

// stageBulkCorpus writes `older` documents dated 2026-06 and `newer` documents dated
// 2027-01-01, all with the same text.
//
// The two groups are separated in the WALK's own order as well as by date: filepath.WalkDir
// visits them by name, and every 2026-… name sorts before every 2027-… one. That is what
// §2g needs — the newer documents sit past the seats, so an unnarrowed answer cannot
// contain them.
func stageBulkCorpus(t *testing.T, older, newer int) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	for i := 0; i < older; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj",
			fmt.Sprintf("2026-06-%02d-bulk%04d.md", i%28+1, i), stageBulkText, nil)
		require.NoError(t, err)
	}
	for i := 0; i < newer; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj",
			fmt.Sprintf("2027-01-01-late%04d.md", i), stageBulkText, nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	return s
}

// stageWalkedRows is how many of an answer's rows the substring walk found.
func stageWalkedRows(res HybridSearchResult) int {
	n := 0
	for _, m := range res.Matches {
		if m.Match == "exact" || m.Match == "both" {
			n++
		}
	}
	return n
}

// TestTheAnswersSizeFollowsTheSeatsAndNotTheCorpus is §2d.
//
// # What already covers this, and what is NOT observable at R
//
// TestACutAnswerSaysItWasCut writes PhraseSeats+25 matching documents and asserts the
// exact-mode answer holds exactly PhraseSeats of them and says it was cut. That IS this
// property for the substring derivation, and this pin adds the half it does not have:
// that the number is the SEATS and not the caller's `limit`, shown by asking the same
// corpus twice with two limits two orders of magnitude apart and getting the same answer.
// TestAFullPoolIsNotACutAnswer is about which side's mark C.Then inherits and drives the
// set directly.
//
// The RANKED halves are a different matter and are not this pin's: the seats pinned here
// are the ones that bound an ANSWER, which is the substring derivation's. The halves have
// no seats at all now — under the expression MMR's input is the retrieval and what bounds
// a half is the cut that follows it — and what the caller's `limit` does to them is
// visible at R only in what the JUDGE is shown:
// TestTheJudgeIsNotAskedAboutADocumentTheAnswerCannotHold.
//
// BREAK AND RESTORE (2026-08-23 §5, re-demonstrated under the expression): with
// Q.ToCexact's set opened unbounded — q.candidates(1<<20, theAnswer), the seats removed
// and nothing else touched —
//
//	--- FAIL: TestTheAnswersSizeFollowsTheSeatsAndNotTheCorpus/the_answer_holds_the_seats
//	    Error: "213" is not less than "213"
//	    Messages: 213 documents match and the answer holds the seats
//	--- FAIL: .../and_the_number_is_the_seats,_not_the_caller's_limit
//	    Error: Received unexpected error:
//	           search: the field's seats are taken: 202 taken, "2026-06-27-bulk0054.md" not held
//
// The second subtest is caught at the MERGE, and the number it names follows the ranked
// side rather than being a constant. The merged set is opened at PhraseSeats plus what the
// ranked side actually holds (C.answerSeats) — here `limit` is 1, so the ranked half is
// opened at 2 and brings 2, and the merge refuses the 202nd document an exact side that
// broke its own bound offered it. The number has been three things and each was right when
// it was: 206 at 36785e1 (PhraseSeats + 2×the halves' seats), a row count at f34d796 (the
// ranked side uncut, so the sum could never refuse), and 202 now.
func TestTheAnswersSizeFollowsTheSeatsAndNotTheCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswersSizeFollowsTheSeatsAndNotTheCorpus")()
	const corpus = search.PhraseSeats + 13
	s := stageBulkCorpus(t, corpus, 0)

	exact, err := s.SearchFiles("ns", "proj", stageBulkQuery, "content", "", "")
	require.NoError(t, err)

	t.Run("the answer holds the seats", func(t *testing.T) {
		require.Less(t, len(exact.Matches), corpus,
			"%d documents match and the answer holds the seats", corpus)
		require.Len(t, exact.Matches, search.PhraseSeats)
		require.True(t, exact.Truncated, "and the reader is told the answer stopped")
	})

	t.Run("and the number is the seats, not the caller's limit", func(t *testing.T) {
		// A limit two hundred times SMALLER than the answer that comes back. `limit` is
		// contractually forbidden from bounding a substring match
		// (docs/contracts/mcp-v1.md#clause-search-limit), so neither of the two numbers a
		// reader controls — the corpus's size or their own limit — decides how many of
		// these the answer holds. The derivation's seats do.
		//
		// It is an EQUALITY, and it was a pair of bounds until 2026-08-22: the walk used
		// to record a document on the way out rather than after the gate took it, so the
		// one document its seats refused was still marked as retrieved-by-phrase and the
		// count could come back one over. Nothing outside the seats carries provenance
		// now — TestProvenanceDoesNotRunPastTheSeats is that property on its own — and the
		// number here is exact.
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
			stageBulkQuery, "content", 1, "", "")
		require.NoError(t, err)
		require.Equal(t, search.PhraseSeats, stageWalkedRows(res),
			"asked for one, and the substring derivation's seats are what decided: "+
				"%d documents match and the walk's rows are exactly its seats", corpus)
		require.True(t, res.Truncated)
	})
}

// TestARangeBoundsTheWalkRatherThanFilteringItsOutput is §2g.
//
// # What already covers this
//
// TestANarrowedSearchNarrowsTheWholeAnswer holds the NARROWING at R over 46987ed's
// fixture — 32 documents, 10 in the range — and TestTheRangeBoundsThePostingsWalk holds
// the POSTINGS side of the second half as a measurement, counting decoded postings
// through a counting source. Neither holds the second half for the WALK, and the walk is
// the side where the range is checked before the file is read.
//
// # What distinguishes bounding from filtering at R, since the rows would be the same
//
// The seats. A walk that is bounded by the range spends its PhraseSeats on documents
// inside the range; a walk that runs unbounded and has its output filtered spends them on
// whatever it meets first, and the range then removes most of what it seated. This corpus
// is built so the two answers differ: 205 documents outside the range sort before every
// document inside it in the walk's own order, so an unbounded walk fills all 200 seats
// before it reaches the first document the reader asked for. A narrowed search returning
// those eight documents is therefore something a post-filter cannot produce, whatever
// order it filters in.
//
// BREAK AND RESTORE (2026-08-22 §2g): with the range test removed from the head of
// FSGitStorage.walkMatches — the walk unbounded — and the equivalent test applied to the
// answer's rows in FSGitStorage.searchHybrid instead, which is the arrangement 8b8814a
// replaced:
//
//	--- FAIL: TestARangeBoundsTheWalkRatherThanFilteringItsOutput/the_narrowed_answer_is_the_documents_asked_for
//	    Error: Not equal: expected: 8 actual: 0
//	    Messages: the walk spent its seats inside the range
func TestARangeBoundsTheWalkRatherThanFilteringItsOutput(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARangeBoundsTheWalkRatherThanFilteringItsOutput")()
	const (
		older = search.PhraseSeats + 5
		newer = 8
	)
	s := stageBulkCorpus(t, older, newer)
	ctx := context.Background()

	t.Run("unnarrowed, the seats are spent before the newer documents are reached", func(t *testing.T) {
		whole, err := s.SearchFilesHybrid(ctx, "ns", "proj", stageBulkQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.True(t, whole.Truncated)
		for _, m := range whole.Matches {
			if m.Match != "exact" && m.Match != "both" {
				// The ranked halves reach the newer documents and are bounded by
				// `limit`, not by the walk's seats. They are not what this is about.
				continue
			}
			require.NotContains(t, m.Path, "2027-01-01-late",
				"%s: the walk stopped at its seats, %d documents earlier in its own order",
				m.Path, older)
		}
	})

	t.Run("the narrowed answer is the documents asked for", func(t *testing.T) {
		narrowed, err := s.SearchFilesHybrid(ctx, "ns", "proj", stageBulkQuery, "content", 10,
			"2027-01-01", "2027-01-01")
		require.NoError(t, err)
		require.Equal(t, newer, stageWalkedRows(narrowed),
			"the walk spent its seats inside the range")
		require.Len(t, narrowed.Matches, newer)
		for _, m := range narrowed.Matches {
			require.Contains(t, m.Path, "2027-01-01-late", "%s", m.Path)
		}
		require.False(t, narrowed.Truncated,
			"and the answer ENDED: every document of the period reached the reader")
	})
}
