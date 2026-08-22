package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// The two arithmetic fixes of 2026-08-22, pinned at R.
//
// Same shape as the pins in rows_pins_test.go and stage_pins_test.go: a corpus is put in
// front of the DOOR, a question is asked through it, and the rows are the verdict.
// Nothing here calls a stage, a gate or a seat.

// ---------------------------------------------------------------------------
// §1 — the seats follow the limit
// ---------------------------------------------------------------------------

const seatPinDims = 8

// seatPinQuery is a literal phrase EVERY document in seatPinCorpus contains. So the
// substring walk finds all of them, every one of them is exempt from the caller's `limit`
// (docs/contracts/mcp-v1.md#clause-search-limit), and both answers below hold the same ten
// rows whatever limit was asked.
//
// That is what makes the pin about the seats and not about the answer's size: WHICH
// documents come back cannot vary here, and the only thing left that can is what each row
// says found it.
const seatPinQuery = "beacon stands"

// seatPinDocs is the corpus's size, and it is chosen against the derivation. A ranked
// half is opened at the WINDOW, which is twice the seats (Q.window), and the seats are
// poolPerRow per offered row: so a question offering one row reaches six documents of the
// meaning retrieval and a question offering two reaches twelve. Ten documents sits
// between them — past what the narrow question's pool can hold, inside what the wide
// one's can.
const seatPinDocs = 10

// seatPinDeep is the NINTH document by cosine, and the ninth is not an edge. The narrow
// question's meaning half is opened at six places and the wide one's at twelve, so this
// document is two clear of the first boundary and two clear of the second; nothing about
// the pin turns on the one document a full set is offered and refuses.
const seatPinDeep = "sea-08.md"

// seatPinHead is the FIRST document by cosine. It is in front of the meaning retrieval
// however narrow the pool is, and it is here so the pin says what changed and what did
// not: the retrieval did not stop being reached, it stopped reaching as far.
const seatPinHead = "sea-00.md"

// seatPinCorpus is ten documents with the same words and descending cosines: sea-00.md at
// 0.95 down to sea-09.md at 0.86, all above the retrieval's floor, so the meaning
// retrieval's order is their name order and how far into it a search gets is the seats.
func seatPinCorpus(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: seatPinDims, vec: map[string][]float64{
		seatPinQuery: pinConeVec(seatPinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: seatPinDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	for i := 0; i < seatPinDocs; i++ {
		path := fmt.Sprintf("sea-%02d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", path,
			"the beacon stands over the water and is seen from the sea", nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0,
				document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(seatPinDims, 2, 0.95-0.01*float64(i)))}))
	}
	s.setVectorProjectReady("ns", "proj")
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")
	return s
}

// TestTheSeatsFollowTheLimitAndAreVisibleInWhatFoundARow is §3's first pin.
//
// # What it is about
//
// A field's seats are DERIVED from the caller's `limit` (search.seatsFor) and are no
// longer max(limit, candidateSeats). Two questions over one corpus, differing in nothing
// but the limit, therefore have different-sized pools in front of the fusion — and this
// asks whether that is true of the shipped path rather than of the constant.
//
// # How a pool is seen at R at all
//
// Not by the answer's size: the rows here are the same ten either way, because a
// substring match is exempt from the limit. It is seen in PROVENANCE. `match` says which
// retrieval found a document, and a document the meaning retrieval never reached is a
// document whose row says `exact` where a wider pool would have said `both`. The row is
// the same row and the document is the same document; what changed is what the search had
// in front of it.
//
// This is the half of the question 2026-08-22 §2d recorded as NOT observable, and it was
// not observable then: under max(limit, candidateSeats) a narrow limit did not narrow
// anything, so there was nothing at R to see. The derivation is what makes it visible.
//
// BREAK AND RESTORE (2026-08-22 §3): with the comparison put back in search.seatsFor —
//
//	func seatsFor(limit int) int {
//	    if limit <= 0 { limit = DefaultAdditions }
//	    if limit < 30 { limit = 30 }
//	    return limit
//	}
//
// both questions open the same thirty-seat pool and the narrow one reaches the ninth
// document after all:
//
//	--- FAIL: TestTheSeatsFollowTheLimitAndAreVisibleInWhatFoundARow/one_row_offered_reaches_six_documents_of_the_meaning_retrieval
//	    Error: Not equal: expected: "exact" actual  : "both"
//	    Messages: sea-08.md is past a pool of six and the walk is what found it
func TestTheSeatsFollowTheLimitAndAreVisibleInWhatFoundARow(t *testing.T) {
	s := seatPinCorpus(t)
	ctx := context.Background()

	narrow, err := s.SearchFilesHybrid(ctx, "ns", "proj", seatPinQuery, "content", 1, "", "")
	require.NoError(t, err)
	wide, err := s.SearchFilesHybrid(ctx, "ns", "proj", seatPinQuery, "content", 2, "", "")
	require.NoError(t, err)

	t.Run("the two answers hold the same documents", func(t *testing.T) {
		require.Len(t, narrow.Matches, seatPinDocs,
			"every document is a substring match and no limit bounds one")
		require.Len(t, wide.Matches, seatPinDocs)
	})

	t.Run("one row offered reaches six documents of the meaning retrieval", func(t *testing.T) {
		head, ok := stagePinRow(narrow, seatPinHead)
		require.True(t, ok, "%s is in the rows", seatPinHead)
		require.Equal(t, "both", head.Match,
			"the closest document is in front of the fusion at any pool size")

		deep, ok := stagePinRow(narrow, seatPinDeep)
		require.True(t, ok, "%s is in the rows", seatPinDeep)
		require.Equal(t, "exact", deep.Match,
			"%s is past a pool of six and the walk is what found it", seatPinDeep)
	})

	t.Run("two rows offered reach twelve, and the same document is found twice over", func(t *testing.T) {
		deep, ok := stagePinRow(wide, seatPinDeep)
		require.True(t, ok, "%s is in the rows", seatPinDeep)
		require.Equal(t, "both", deep.Match,
			"one more row offered is one more pool, and %s is inside it", seatPinDeep)
	})
}

// ---------------------------------------------------------------------------
// §2 — the walk records what it seated
// ---------------------------------------------------------------------------

// seatWalkQuery is the literal every document of seatWalkCorpus carries.
const seatWalkQuery = "the lamp was lit"

// seatWalkTarget is the document that sits one place PAST the substring derivation's
// seats in the walk's own order — filepath.WalkDir visits by name and this name is the
// last of them — and the only document in the corpus with a stored vector.
//
// So it is the document the walk offers and the gate refuses, and it is also the one
// document a ranked half can bring into the answer on its own. Both halves of the defect
// meet on it: it is refused a seat, and it is in the rows.
const seatWalkTarget = "doc-0200.md"

// seatWalkCorpus is PhraseSeats+1 documents with the same words, named in walk order, and
// only the last of them indexed.
func seatWalkCorpus(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: seatPinDims, vec: map[string][]float64{
		seatWalkQuery: pinConeVec(seatPinDims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: seatPinDims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	for i := 0; i <= search.PhraseSeats; i++ {
		path := fmt.Sprintf("doc-%04d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", path,
			"the lamp was lit and nothing else happened", nil)
		require.NoError(t, werr)
	}
	require.NoError(t, st.PutFileChunks(seatWalkTarget, []byte(seatWalkTarget),
		[]document.Chunk{mustStoredChunk(t, seatWalkTarget, 0,
			document.Span{StartLine: 0, EndLine: 1}, pinConeVec(seatPinDims, 2, 0.9))}))
	s.setVectorProjectReady("ns", "proj")
	require.True(t, s.WaitForWAL(180*time.Second), "WAL drain")
	markComplete(t, s)
	return s
}

// TestProvenanceDoesNotRunPastTheSeats is §3's second pin.
//
// # What it is about
//
// The substring derivation seats PhraseSeats documents, and the walk is pulled once more
// than that — the pull that finds the seats full. That last document is not held. Until
// 2026-08-22 it was nevertheless RECORDED as retrieved-by-phrase, so a ranked half
// bringing it into the answer produced a row marked as the walk's for a document the walk
// does not have, and the count of what the walk returned ran one past its seats.
//
// # Why the corpus is built this way
//
// The defect is only visible on a document that is both refused a seat AND in the answer,
// so the corpus makes one: PhraseSeats+1 documents that all match the phrase, named so
// that the target is last in walk order, and the target alone indexed — the one document
// a ranked half can seat that the walk could not.
//
// BREAK AND RESTORE (2026-08-22 §3): with projectCorpus.Phrase recording on the way out
// again — `c.phrase[m.Path] = found` moved back above `if !yield(found)`, nothing else
// touched —
//
//	--- FAIL: TestProvenanceDoesNotRunPastTheSeats/the_walks_rows_are_its_seats
//	    Error: Not equal: expected: 200 actual  : 201
//	    Messages: 201 documents match and the derivation seats 200 of them
func TestProvenanceDoesNotRunPastTheSeats(t *testing.T) {
	s := seatWalkCorpus(t)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
		seatWalkQuery, "content", 5, "", "")
	require.NoError(t, err)

	t.Run("the walks rows are its seats", func(t *testing.T) {
		require.Equal(t, search.PhraseSeats, stageWalkedRows(res),
			"%d documents match and the derivation seats %d of them",
			search.PhraseSeats+1, search.PhraseSeats)
	})

	t.Run("and the document it refused says what did find it", func(t *testing.T) {
		row, ok := stagePinRow(res, seatWalkTarget)
		require.True(t, ok,
			"%s is in the answer: the meaning retrieval seated it", seatWalkTarget)
		require.Equal(t, "semantic", row.Match,
			"the walk offered %s and the seats refused it, so the walk did not find it",
			seatWalkTarget)
	})
}
