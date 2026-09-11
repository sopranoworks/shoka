package libbench

// The rank probe must measure retrieval and NOTHING ELSE (2026-08-12 directive "rank check").
//
// Two properties are worth more than any number it prints:
//
//   - it cannot ask a question. Three directives in a row spent an hour answering questions
//     on a corpus that a five-minute retrieval check would have rejected, so a probe that
//     could quietly fall into the answering path would defeat its own purpose. There is no
//     Client on RankOptions and no llm.Client is constructed here; the test asserts the
//     recorded ranks are consistent with the candidate list, which is all the probe produces.
//   - the ranks it reports are positions in the list PRODUCTION returned. Nothing here
//     re-sorts the fused order; the per-half ranks are derived from the signals the hits
//     carry, and the test pins that they agree with those signals.
//
// Hermetic: fake embedder, no network, no model.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func rankProbeSpec(seed uint64) Spec {
	s := DefaultSpec()
	s.Seed = seed
	s.Documents = 80
	s.Questions = 6
	s.MinLines, s.MaxLines = 8, 20
	s.NotFoundFraction = 0
	s.SupersededFraction = 0
	s.RedundancyFraction = 1
	s.RedundancyDuplication = []string{RedDupSingle}
	s.RedundancyCompleteness = []string{RedSplit}
	s.RedundancyProximity = []string{RedFar}
	s.RedundancyHost = []string{RedHostOwn, RedHostForeign}
	s.RedundancyComplementDecoys = 2
	return s
}

// TestRank_ProbeRecordsPositionsInTheReturnedList — every recorded rank must be a position in
// the candidate list the probe also carries, and the per-half ranks must agree with the
// signals those candidates carry. A rank that does not correspond to the list is a number
// about nothing.
func TestRank_ProbeRecordsPositionsInTheReturnedList(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRank_ProbeRecordsPositionsInTheReturnedList")()
	spec := rankProbeSpec(0x2A11)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	rep, err := RankProbe(t.Context(), runnerConfig(), corpus, RankOptions{
		Embedder: &runnerEmbedder{dims: 8}, IndexTimeout: 2 * time.Minute,
	})
	require.NoError(t, err)
	require.NotEmpty(t, rep.Rows)
	assert.Equal(t, RankLimit(), rep.Limit)
	assert.Equal(t, RankSeatCut(), rep.SeatCut)
	// open.md item BX: the report states what its index costs on disk, without the
	// caller having touched the temporary directory RankProbe built and already
	// removed (ic.Close ran before RankProbe returned).
	assert.Positive(t, rep.IndexBytes, "the report must state the vector index's size on disk")

	factorial := 0
	for _, q := range corpus.Questions {
		if q.RedCell != "" {
			factorial++
		}
	}
	assert.Equal(t, factorial, len(rep.Rows), "one row per factorial question, and no others")

	for _, row := range rep.Rows {
		require.Emptyf(t, row.Error, "%s", row.QuestionID)
		require.NotEmpty(t, row.Candidates)
		assert.Equal(t, len(row.Candidates), row.Returned)
		assert.LessOrEqual(t, row.Returned, RankLimit())

		at := map[string]int{}
		for i, c := range row.Candidates {
			assert.Equal(t, i+1, c.Fused, "%s: candidates are numbered in returned order", row.QuestionID)
			if _, seen := at[c.Path]; !seen {
				at[c.Path] = c.Fused
			}
			// A signal's rank exists exactly when the signal does. "Absent from this half"
			// and "last in this half" are different facts and the breakdown exists to tell
			// them apart.
			assert.Equalf(t, c.Sim != nil, c.SimRank > 0, "%s: %s similarity rank", row.QuestionID, c.Path)
			assert.Equalf(t, c.Lex != nil, c.LexRank > 0, "%s: %s lexical rank", row.QuestionID, c.Path)
		}

		assert.Equalf(t, at[row.ComplementPath], row.ComplementRank,
			"%s: the complement's recorded rank must be its position in the list", row.QuestionID)
		require.Len(t, row.GroupRanks, len(row.DuplicatePaths))
		best := 0
		for i, p := range row.DuplicatePaths {
			assert.Equalf(t, at[p], row.GroupRanks[i], "%s: group document %s", row.QuestionID, p)
			if r := at[p]; r > 0 && (best == 0 || r < best) {
				best = r
			}
		}
		assert.Equal(t, best, row.GroupBestRank, "%s: group best", row.QuestionID)
	}
}

// TestRank_ProbeRefusesWithoutTheVectorHalf — the recorded rank-1 results are FUSED ranks. A
// probe that silently measured the lexical half alone would produce numbers that look
// comparable with them and are not.
func TestRank_ProbeRefusesWithoutTheVectorHalf(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRank_ProbeRefusesWithoutTheVectorHalf")()
	corpus, err := Generate(rankProbeSpec(0x2A12))
	require.NoError(t, err)

	cfg := runnerConfig()
	cfg.Vector = false
	_, err = RankProbe(t.Context(), cfg, corpus, RankOptions{Embedder: &runnerEmbedder{dims: 8}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vector half")
}

// TestRank_HalfRanksFollowTheSignal pins the derivation the per-half columns rest on: the
// position is by score, best first, and a document without the signal gets no position at
// all rather than the last one.
func TestRank_HalfRanksFollowTheSignal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRank_HalfRanksFollowTheSignal")()
	f := func(v float64) *float64 { return &v }
	hits := []librarian.Hit{
		{Path: "b.md", Similarity: f(0.2), Lexical: f(9)},
		{Path: "a.md", Similarity: f(0.9)},
		{Path: "c.md", Lexical: f(11)},
	}
	sim := halfRanks(hits, func(h librarian.Hit) *float64 { return h.Similarity })
	lex := halfRanks(hits, func(h librarian.Hit) *float64 { return h.Lexical })

	assert.Equal(t, 1, sim["a.md"])
	assert.Equal(t, 2, sim["b.md"])
	assert.Equal(t, 0, sim["c.md"], "a document with no similarity has no similarity rank")
	assert.Equal(t, 1, lex["c.md"])
	assert.Equal(t, 2, lex["b.md"])
	assert.Equal(t, 0, lex["a.md"])
}
