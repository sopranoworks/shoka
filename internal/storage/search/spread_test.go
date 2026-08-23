package search

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// The resemblance pins: what R carries about how spread out the answer is, held
// at the answer itself. The corpus-scale separation pin lives beside the
// generator (libbench, TestSpread_*), and the wire pin beside the MCP session
// (tests/search_files_mcp_test.go); these hold the semantics.

// storedChunk is a chunk carrying words AND the vector its part embedded to —
// the state a ranked candidate is in when the answer is made from it.
func storedChunk(t *testing.T, path string, v []float64, text string) document.Chunk {
	t.Helper()
	ch, err := document.NewStoredChunk(document.NewFileRef(path), 0, document.Span{}, mustVec(v), text)
	require.NoError(t, err)
	return ch
}

// TestResembles_PointsBackwardAtTheMostSimilarEarlierRow: each row after the
// first carries the largest cosine to a row ABOVE it and the path of that row;
// the first row carries nothing, at every shape.
func TestResembles_PointsBackwardAtTheMostSimilarEarlierRow(t *testing.T) {
	corpus := &testCorpus{name: "resembles"}
	q := askOf(t, corpus, "a question", 0)
	c := q.candidates(4, theAnswer)
	// a and c are near-copies (cos ≈ 0.995); b sits apart from both (cos ≈ 0.09).
	require.NoError(t, c.admit(storedChunk(t, "a.md", unit(1, 0.1), "the original"), 3))
	require.NoError(t, c.admit(storedChunk(t, "b.md", unit(0.1, 1), "something else"), 2))
	require.NoError(t, c.admit(storedChunk(t, "c.md", unit(1, 0.12), "the restatement"), 1))

	rows := c.MakeResult().Matches
	require.Len(t, rows, 3)
	require.Nil(t, rows[0].Resembles,
		"the first row has no earlier row, so nothing was measured for it")
	require.NotNil(t, rows[1].Resembles)
	require.Equal(t, "a.md", rows[1].Resembles.Path,
		"the only earlier row is a.md, whatever the value")
	require.Less(t, rows[1].Resembles.Similarity, 0.5,
		"b resembles nothing above it strongly, and the value says so")
	require.NotNil(t, rows[2].Resembles)
	require.Equal(t, "a.md", rows[2].Resembles.Path,
		"c is a near-copy of a, not of b, and the pointer names WHICH row")
	require.Greater(t, rows[2].Resembles.Similarity, 0.99,
		"a restatement reads as one against the same answer's background")
}

// TestResembles_AbsentIsNotMeasuredAndNotZero: the degenerate cases §2 decided.
// One row, no rows, and rows with no vectors all carry ABSENCE — never 0.0,
// which would be a measurement that was not taken.
func TestResembles_AbsentIsNotMeasuredAndNotZero(t *testing.T) {
	corpus := &testCorpus{name: "degenerate"}
	q := askOf(t, corpus, "a question", 0)

	one := q.candidates(2, theAnswer)
	require.NoError(t, one.admit(storedChunk(t, "only.md", unit(1, 0), "alone"), 1))
	rows := one.MakeResult().Matches
	require.Len(t, rows, 1)
	require.Nil(t, rows[0].Resembles, "a single row has no pair to be measured against")

	require.Empty(t, q.candidates(2, theAnswer).MakeResult().Matches,
		"no rows carry nothing, vacuously")

	// The degrade route's shape: candidates with no vectors at all, and a corpus
	// with no stored parts to fall back to (BestPart answers false for every
	// path, exactly as a never-embedded corpus does).
	deg := q.candidates(3, theAnswer)
	require.NoError(t, deg.admit(namedChunk(t, "x.md", 0, "term hit"), 2))
	require.NoError(t, deg.admit(namedChunk(t, "y.md", 0, "term hit too"), 1))
	for _, m := range deg.MakeResult().Matches {
		require.Nil(t, m.Resembles,
			"no vector on either side means no pair was measured, for every row")
	}
}

// TestResembles_IsMeasuredOverTheAnswersRowsAndNothingWider: the values are a
// statement about the rows the caller SEES — after the ordering and the limit —
// not about the set's whole population. A near-copy the limit cut away must not
// be what a surviving row points at: the pointer names an earlier ROW, always.
//
// This is the pin the "compute it over the wrong set" break turns red.
func TestResembles_IsMeasuredOverTheAnswersRowsAndNothingWider(t *testing.T) {
	corpus := &testCorpus{
		name: "population",
		// Every document was ranked by the meaning retrieval, so the ordering
		// keeps the set's own order and the limit cuts the tail.
		byMeaning: map[string]Retrieved{
			"top.md":   {At: chunkOf("top.md", 0), Score: 0.9},
			"kept.md":  {At: chunkOf("kept.md", 0), Score: 0.8},
			"cut.md":   {At: chunkOf("cut.md", 0), Score: 0.7},
			"cut2.md":  {At: chunkOf("cut2.md", 0), Score: 0.6},
			"cut3.md":  {At: chunkOf("cut3.md", 0), Score: 0.5},
			"cut4.md":  {At: chunkOf("cut4.md", 0), Score: 0.4},
			"cut5.md":  {At: chunkOf("cut5.md", 0), Score: 0.3},
			"cut6.md":  {At: chunkOf("cut6.md", 0), Score: 0.2},
			"cut7.md":  {At: chunkOf("cut7.md", 0), Score: 0.15},
			"cut8.md":  {At: chunkOf("cut8.md", 0), Score: 0.12},
			"cut9.md":  {At: chunkOf("cut9.md", 0), Score: 0.1},
			"cut10.md": {At: chunkOf("cut10.md", 0), Score: 0.05},
		},
	}
	q := askOf(t, corpus, "a question", 2)
	c := q.candidates(noBound, aPool)
	// The population: kept.md's NEAR-COPY sits past the limit (cut.md, cosine
	// ≈ 1 with kept.md), and the two rows the answer offers sit apart (≈ 0.09).
	require.NoError(t, c.admit(storedChunk(t, "top.md", unit(1, 0.1), "the top"), 0.9))
	require.NoError(t, c.admit(storedChunk(t, "kept.md", unit(0.1, 1), "the second"), 0.8))
	require.NoError(t, c.admit(storedChunk(t, "cut.md", unit(0.1, 1), "the second's twin"), 0.7))
	for i, p := range []string{"cut2.md", "cut3.md", "cut4.md", "cut5.md", "cut6.md", "cut7.md", "cut8.md", "cut9.md", "cut10.md"} {
		require.NoError(t, c.admit(storedChunk(t, p, unit(1, float64(i+2)), "filler"), 0.6-float64(i)*0.05))
	}

	res := c.MakeResult()
	require.Len(t, res.Matches, 2, "limit 2, no exempt matches: two rows")
	rows := res.Matches
	require.Nil(t, rows[0].Resembles)
	require.NotNil(t, rows[1].Resembles)
	require.Equal(t, "top.md", rows[1].Resembles.Path,
		"kept.md's twin was cut from the answer; the only earlier ROW is top.md, "+
			"and a pointer at cut.md would be a statement about rows the caller cannot see")
	require.Less(t, rows[1].Resembles.Similarity, 0.5,
		"and the value is the cosine against that row, not against the cut twin")

	// The same rule, spelled as the invariant the wire pin re-asserts: every
	// pointer names an EARLIER row of this same answer.
	seen := map[string]int{}
	for i, m := range rows {
		if m.Resembles != nil {
			at, ok := seen[m.Resembles.Path]
			require.True(t, ok && at < i, "row %d points at %q, which is not an earlier row", i, m.Resembles.Path)
		}
		seen[m.Path] = i
	}
}
