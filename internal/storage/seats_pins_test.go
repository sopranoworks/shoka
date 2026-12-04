package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The two arithmetic fixes of 2026-08-22, pinned at R.
//
// Same shape as the pins in rows_pins_test.go and stage_pins_test.go: a corpus is put in
// front of the DOOR, a question is asked through it, and the rows are the verdict.
// Nothing here calls a stage, a gate or a seat.

// ---------------------------------------------------------------------------
// §1 — the seats follow the limit
// ---------------------------------------------------------------------------

const seatPinDims = 12

// seatPinQuery has two terms and is a literal substring of nothing in seatPinCorpus, so
// every row here is an ADDITION and `limit` bounds all of them.
const seatPinQuery = "beacon lantern"

// The corpus, by construction. Six documents, and the two halves rank them in opposite
// orders — which is what makes the fusion wider than either half and therefore wider than
// what the answer can hold:
//
//	near-a/b/c.md   both terms are absent but one; their vectors sit closest to the
//	                question, so the MEANING half ranks them first and the TERM half last.
//	both-d/e/f.md   they carry both query terms, so the TERM half ranks them first; their
//	                vectors sit furthest, so the meaning half ranks them last.
//
// At `limit: 3` each half hands on three, RRF interleaves them, and the fused six is
// twice what the answer offers. Everything past the third is a document that cannot reach
// a reader — which is exactly what the judge must not be asked about.
var (
	seatPinNear = []string{"2026-08-06-near-a.md", "2026-08-05-near-b.md", "2026-08-04-near-c.md"}
	seatPinBoth = []string{"2026-08-03-both-d.md", "2026-08-02-both-e.md", "2026-08-01-both-f.md"}
)

// seatPinUnseen is a document the FUSION holds and the answer cannot offer: it sits past
// the third place in the fused order, and it is the one the judge below scores above
// everything else. The names carry dates so that every tie in the fixture — the term
// half's, whose three documents score alike, and RRF's, whose two inputs rank alike — is
// broken by the corpus's own order rather than by whatever the store happened to do
// first.
const seatPinUnseen = "2026-08-01-both-f.md"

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

	put := func(path, body string, c float64, axis int) {
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]document.Chunk{mustStoredChunk(t, path, 0,
				document.Span{StartLine: 0, EndLine: 1}, pinConeVec(seatPinDims, axis, c))}))
	}
	for i, p := range seatPinNear {
		put(p, "the beacon stands over the water, in "+p, 0.90-0.02*float64(i), 2+i)
	}
	for i, p := range seatPinBoth {
		put(p, "a lantern beside the beacon, and the beacon again, in "+p, 0.60-0.02*float64(i), 5+i)
	}
	markComplete(t, s)
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// TestTheJudgeIsNotAskedAboutADocumentTheAnswerCannotHold is §4's pin, at R.
//
// # What it replaces, and why that pin could no longer say anything
//
// TestTheSeatsFollowTheLimitAndAreVisibleInWhatFoundARow, which asked one corpus two
// questions differing only in `limit` and read the PROVENANCE of a row: under 996c793 a
// narrow limit opened a narrow pool, so a document past it came back `exact` where a wider
// pool said `both`. Under
//
//	C = Truncate(RRF(Truncate(MMR(Cvec), limit), Truncate(MMR(Clex), limit)), limit)
//
// there is no pool to be narrow. Each half is opened at NO width — MMR's input is the
// retrieval — so every retrieval reaches every document it can whatever the caller asked,
// and what a row says found it no longer varies with `limit` at all. The pin's subject
// dissolved; it did not weaken.
//
// # What IS observable at R, and what is not
//
// Not a half's own width. The expression writes `Truncate(MMR(Cvec), limit)`, and cutting
// a half there is what the temporal gates proved cannot be done: `C.arranged` reaches past
// `limit` on purpose — a substring match is exempt from it entirely, and the recency place
// (C.reading) may promote the newest matching document from anywhere in the ranking —
// so a half cut to `limit` removes the material both rules select from. Both halves
// therefore keep what MMR did not select, ranked behind what it did (search.C.diversified).
//
// What IS observable is the JUDGE. A reranker reorders and never adds, so what it is
// SHOWN decides which of the fusion can be promoted into the answer — and it is shown what
// the answer can hold and no more, which is where cutting early pays. Here the fusion is
// six documents wide (the two halves rank the corpus in opposite orders) and the answer
// offers three; the judge scores the FOURTH above everything, and it must not reach the
// rows.
//
// The reads are bounded by the same number and in the same place: the words are read for
// what the selection kept (search.C.located), so a passage the judge is not shown is a
// file nothing opened.
//
// BREAK AND RESTORE (2026-08-23 §4): with the two widths the expression removed put back
// — `pool := c.head(30)` in search.C.rerank, and the words read for the whole fusion
// (`fused.located(fused.Len())` in Q.ToCvec) so the judge has passages to read — the judge
// is shown all six, promotes the one it likes, and it opens the answer:
//
//	--- FAIL: TestTheJudgeIsNotAskedAboutADocumentTheAnswerCannotHold/the_document_past_the_answer_is_not_in_the_rows
//	    Error: []string{"2026-08-01-both-f.md", "2026-08-03-both-d.md", "2026-08-06-near-a.md"}
//	           should not contain "2026-08-01-both-f.md"
//	    Messages: 2026-08-01-both-f.md is past what the answer can hold, so no verdict can put it there
//
// The two lines are one break and not two: the constant pool and the corpus-wide read are
// the same decision — that the judge sees more than the answer can hold — written at the
// two places that make it true. With only the pool widened the judge is handed empty
// passages for the candidates whose words were never read, which is the cut still holding.
func TestTheJudgeIsNotAskedAboutADocumentTheAnswerCannotHold(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgeIsNotAskedAboutADocumentTheAnswerCannotHold")()
	s := seatPinCorpus(t)
	ctx := context.Background()
	const limit = 3

	// A judge that scores ONE passage — seatPinUnseen's — above everything else, and is
	// indifferent between the rest. If it is shown that document it promotes it to the
	// head of the answer; the pin is that it is never shown it.
	s.SetRerankJudge(search.Sending(judgeFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
		out := make([]float64, len(passages))
		for i, p := range passages {
			if strings.Contains(p, seatPinUnseen) {
				out[i] = 1
			}
		}
		return out, nil
	})))

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", seatPinQuery, "content", limit, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the live route, not a degrade")
	rows := pinRows(res)

	t.Run("the answer offers what was asked for", func(t *testing.T) {
		require.Len(t, rows, limit,
			"nothing here is a substring match, so `limit` bounds every row")
	})

	t.Run("the document past the answer is not in the rows", func(t *testing.T) {
		require.NotContains(t, rows, seatPinUnseen,
			"%s is past what the answer can hold, so no verdict can put it there", seatPinUnseen)
	})

	t.Run("and the fusion was wider than the answer, so there was something to refuse", func(t *testing.T) {
		// The guard the pin rests on: both halves reached the corpus, and they ranked
		// it differently, so the fused set really did hold more than three.
		wide, werr := s.SearchFilesHybrid(ctx, "ns", "proj", seatPinQuery, "content", 6, "", "")
		require.NoError(t, werr)
		require.Len(t, pinRows(wide), len(seatPinNear)+len(seatPinBoth),
			"asked for six, the same corpus offers six — the narrow answer was a cut and not an empty corpus")
		require.Contains(t, pinRows(wide), seatPinUnseen,
			"and %s is one of them, so it is reachable when the answer is wide enough", seatPinUnseen)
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
	s.concludeVectorPass("ns", "proj", 0, 0)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	return s
}

// TestProvenanceDoesNotRunPastTheSeats is 2026-08-22 §3's second pin, unchanged by the
// expression and re-demonstrated under it (2026-08-23 §5).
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
	defer testspan.Open(t, testspan.Assert, "TestProvenanceDoesNotRunPastTheSeats")()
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
		// The target document matches the phrase word-for-word, so the term
		// retrieval measures it too (item GP's own case) even though the seats
		// refused the phrase walk's OWN seat for it — which is the fact this
		// guard actually checks.
		require.Equal(t, "lexical_semantic", row.Match,
			"the walk offered %s and the seats refused it, so the walk did not find it",
			seatWalkTarget)
	})
}
