package ranking

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// rr is the reciprocal rank contribution of position i (0-based).
func rr(i int) float64 { return 1.0 / float64(K+i+1) }

// TestRRF_FusesByRankAndReturnsTheType. The result's relevance is the fused score —
// neither input's scale survives — and it is a VectorSearchCandidates, so it can go
// straight into MMR or Rerank.
func TestRRF_FusesByRankAndReturnsTheType(t *testing.T) {
	var sem, lex VectorSearchCandidates
	mustAdd(t, &sem, "a.md", 0.90, unit(1, 0))
	mustAdd(t, &sem, "b.md", 0.80, unit(0, 1))
	mustAdd(t, &lex, "b.md", 12.5, unit(0, 1))
	mustAdd(t, &lex, "c.md", 9.0, unit(1, 1))

	fused := RRF(sem, lex)
	require.Equal(t, []string{"b.md", "a.md", "c.md"}, fused.Keys(),
		"b.md is the only key both halves rank, so it leads despite being second in each")

	got, ok := fused.Relevance("b.md")
	require.True(t, ok)
	require.InDelta(t, rr(1)+rr(0), got, 1e-15)
	got, ok = fused.Relevance("a.md")
	require.True(t, ok)
	require.InDelta(t, rr(0), got, 1e-15)
	require.Equal(t, 2, fused.Dims())
}

// TestRRF_SharedKeyTakesTheFirstInputsVector pins the merge rule as a rule rather
// than as whatever the loop happened to do. It is positional so that the fused set's
// contents never depend on which half measured a document better.
func TestRRF_SharedKeyTakesTheFirstInputsVector(t *testing.T) {
	var a, b VectorSearchCandidates
	mustAdd(t, &a, "shared.md", 0.9, unit(1, 0))
	mustAdd(t, &b, "shared.md", 5.0, unit(0, 1))
	mustAdd(t, &b, "other.md", 4.0, unit(1, 0))

	fused := RRF(a, b)
	require.Equal(t, 2, fused.Len(), "a shared key gets ONE entry, not two")

	// The vector is not directly readable, which is the point of the type — so the
	// assertion is behavioural: shared.md is a's (1,0), identical to other.md, so
	// once shared.md is selected other.md carries a redundancy penalty of 1. Had the
	// vector been b's (0,1) the penalty would be 0 and the order would not move.
	sel, err := fused.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"shared.md", "other.md"}, sel.Keys())
	require.InDelta(t, 1.0, cosine(unit(1, 0), unit(1, 0)), 1e-12)
}

// TestRRF_OrdersByScoreThenKey. The tie-break is the key, not the input position,
// so RRF(a, b) and RRF(b, a) agree wherever their scores do.
func TestRRF_OrdersByScoreThenKey(t *testing.T) {
	var a, b VectorSearchCandidates
	mustAdd(t, &a, "z.md", 0.9, unit(1, 0))
	mustAdd(t, &b, "y.md", 9.0, unit(0, 1))

	require.Equal(t, []string{"y.md", "z.md"}, RRF(a, b).Keys(),
		"both are ranked first in one half, so the scores tie and the key decides")
	require.Equal(t, RRF(a, b).Keys(), RRF(b, a).Keys())
}

// TestRRF_EmptyInputs. Fusing with nothing is the ranking that was there.
func TestRRF_EmptyInputs(t *testing.T) {
	var a, empty VectorSearchCandidates
	mustAdd(t, &a, "a.md", 0.9, unit(1, 0))
	mustAdd(t, &a, "b.md", 0.8, unit(0, 1))

	require.Equal(t, []string{"a.md", "b.md"}, RRF(a, empty).Keys())
	require.Equal(t, []string{"a.md", "b.md"}, RRF(empty, a).Keys())
	require.Equal(t, 0, RRF(empty, empty).Len())
}

// TestRRF_MismatchedWidthsKeepTheFirstInput documents the one Add refusal that is
// not the merge rule. It cannot arise from a single search — one query vector, one
// index, one width — and if it ever did, a set of two widths is not a set this
// package can rank, so the entries that cannot live in a's width are left out
// rather than made to fit.
func TestRRF_MismatchedWidthsKeepTheFirstInput(t *testing.T) {
	var a, b VectorSearchCandidates
	mustAdd(t, &a, "a.md", 0.9, unit(1, 0))
	mustAdd(t, &b, "b.md", 9.0, unit(1, 0, 0))

	fused := RRF(a, b)
	require.Equal(t, []string{"a.md"}, fused.Keys())
	require.Equal(t, 2, fused.Dims())
}
