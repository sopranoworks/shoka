package ranking

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Sets derived through fromAdmitted SHARE their candidates' vector backing arrays
// with the set they came from. That is the point — it is what removes two of the
// four per-search vector copies — and it is safe for exactly one reason: nothing in
// this package writes to a vector after admission.
//
// TestAddIsTheOnlyWayIn's R4 enforces that at the level of assignment. These tests
// enforce the consequence a reader actually cares about: a derived set behaves the
// same however its source is used afterwards, and vice versa.

// TestDerivedSetIsNotDisturbedByItsSource exercises every mutating thing a source
// set can be asked to do, after deriving from it, and asserts the derived sets are
// unchanged in identity, shape AND behaviour.
//
// Behaviour is the load-bearing assertion. Keys and Len would survive a corrupted
// vector untouched; running MMR at a lambda below 1 would not, because that is the
// path that reads every vector through cosine.
func TestDerivedSetIsNotDisturbedByItsSource(t *testing.T) {
	var src VectorSearchCandidates
	mustAdd(t, &src, "a.md", 1.00, unit(1, 0, 0))
	mustAdd(t, &src, "b.md", 0.90, unit(1, 0.02, 0)) // near-duplicate of a.md
	mustAdd(t, &src, "c.md", 0.80, unit(0, 0, 1))

	var other VectorSearchCandidates
	mustAdd(t, &other, "c.md", 5.0, unit(0, 0, 1))
	mustAdd(t, &other, "d.md", 4.0, unit(0, 1, 0))

	viaMMR, err := src.MMR(0.5, 0)
	require.NoError(t, err)
	viaRRF := src.RRF(other)
	viaRerank, _ := src.Rerank(context.Background(),
		judgeStub([]float64{3, 1, 2}), "q", func(Candidate) string { return "p" })

	wantMMR, wantRRF, wantRerank := viaMMR.Keys(), viaRRF.Keys(), viaRerank.Keys()
	// Behaviour, not just shape: a lambda below 1 reads every vector.
	rederive := func(c VectorSearchCandidates) []string {
		out, rerr := c.MMR(0.4, 0)
		require.NoError(t, rerr)
		return out.Keys()
	}
	wantMMRDeep, wantRRFDeep, wantRerankDeep := rederive(viaMMR), rederive(viaRRF), rederive(viaRerank)

	// Everything the source can be asked to do, including the one operation that
	// mutates it.
	require.NoError(t, src.Add(cand("e.md", 0.70, unit(0, 1, 1))))
	require.NoError(t, src.Add(cand("f.md", 0.60, unit(1, 1, 0))))
	if _, err := src.MMR(0, 2); err != nil {
		t.Fatal(err)
	}
	_ = src.RRF(other)
	_, _ = src.Rerank(context.Background(),
		judgeStub([]float64{1, 2, 3, 4, 5}), "q", func(Candidate) string { return "p" })
	_ = src.Keys()

	require.Equal(t, wantMMR, viaMMR.Keys(), "an MMR selection must not follow its source")
	require.Equal(t, wantRRF, viaRRF.Keys(), "a fused set must not follow its source")
	require.Equal(t, wantRerank, viaRerank.Keys(), "a reranked set must not follow its source")
	require.Equal(t, wantMMRDeep, rederive(viaMMR))
	require.Equal(t, wantRRFDeep, rederive(viaRRF))
	require.Equal(t, wantRerankDeep, rederive(viaRerank))
	require.Equal(t, 3, viaMMR.Len(), "the source grew by two; the derived set did not")
}

// TestSourceSetIsNotDisturbedByItsDerivative is the same property in the other
// direction, and it is the one a shared backing array would break most quietly: a
// derived set's items slice has capacity exactly its length, so its first Add
// reallocates instead of writing into whatever the source still owns past its own
// length.
func TestSourceSetIsNotDisturbedByItsDerivative(t *testing.T) {
	var src VectorSearchCandidates
	mustAdd(t, &src, "a.md", 1.0, unit(1, 0))
	mustAdd(t, &src, "b.md", 0.9, unit(0, 1))
	mustAdd(t, &src, "c.md", 0.8, unit(1, 1))

	// Two picks, so the derived set is a strict prefix and the source has entries
	// beyond it — the case where a shared slice would collide.
	derived, err := src.MMR(1.0, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "b.md"}, derived.Keys())

	require.NoError(t, derived.Add(cand("z.md", 0.1, unit(1, -1))))
	require.Equal(t, []string{"a.md", "b.md", "z.md"}, derived.Keys())

	require.Equal(t, []string{"a.md", "b.md", "c.md"}, src.Keys(),
		"the source must not have acquired the derived set's Add")
	require.Equal(t, 3, src.Len())
	require.NotContains(t, src.Keys(), "z.md", "the uniqueness map must not be shared either")

	// And the source can still take an Add of its own with the same key the
	// derivative used, which is only true if the two sets keep separate maps.
	require.NoError(t, src.Add(cand("z.md", 0.2, unit(-1, 1))))
	require.Equal(t, 0.2, src.Relevance("z.md"), "each set holds its own entry for the key")
}

// TestDerivedSetsShareNothingWritable states the aliasing decision as an assertion
// rather than a comment: what IS shared is the vector data, and what is not shared
// is everything a later operation could write — the items slice and the seen map.
func TestDerivedSetsShareNothingWritable(t *testing.T) {
	var src VectorSearchCandidates
	mustAdd(t, &src, "a.md", 1.0, unit(1, 0))
	mustAdd(t, &src, "b.md", 0.5, unit(0, 1))

	derived := fromAdmitted(src.base.items)
	require.Equal(t, src.Keys(), derived.Keys())
	require.Equal(t, src.Dims(), derived.Dims())

	require.Len(t, derived.base.items, len(src.base.items))
	require.Equal(t, len(derived.base.items), cap(derived.base.items),
		"capacity must equal length, so the first Add reallocates rather than writing into the source's array")

	for i := range src.base.items {
		require.Same(t, &src.base.items[i].chunk.Vector().Values()[0], &derived.base.items[i].chunk.Vector().Values()[0],
			"the vector data IS shared — that is the whole saving, and it is safe because nothing writes to it")
	}
	require.NotSame(t, &src.base.items[0], &derived.base.items[0],
		"the candidate structs are not shared: the items slice is the derived set's own")
}

// TestADerivativeDoesNotPinWhatItDidNotSelect answers the lifetime question a
// sharing scheme naturally raises: if a derived set shares its source's arrays, does
// one surviving derivative keep every vector the source held alive, including the
// candidates it rejected?
//
// **No.** fromAdmitted builds a NEW items slice holding only the selected
// candidates, so an unselected candidate is not reachable from the derivative at
// all — its vector becomes collectable as soon as the source does. Sharing is
// per-candidate, not per-set, which is the difference between a bounded working set
// and a ratchet.
func TestADerivativeDoesNotPinWhatItDidNotSelect(t *testing.T) {
	kept, dropped := unit(1, 0, 0), unit(0, 0, 1)
	var src VectorSearchCandidates
	mustAdd(t, &src, "kept.md", 1.0, kept)
	mustAdd(t, &src, "middle.md", 0.9, unit(0, 1, 0))
	mustAdd(t, &src, "dropped.md", 0.8, dropped)

	derived, err := src.MMR(1.0, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"kept.md"}, derived.Keys())

	holds := func(c VectorSearchCandidates, v []float64) bool {
		for i := range c.base.items {
			if c.base.items[i].chunk.Vector() != nil && &c.base.items[i].chunk.Vector().Values()[0] == &v[0] {
				return true
			}
		}
		return false
	}
	require.True(t, holds(derived, kept), "the selected candidate's array is shared, as it must be")
	require.False(t, holds(derived, dropped),
		"an unselected candidate must not be reachable from the derivative — otherwise one "+
			"surviving selection would pin every vector its source ever held")
	require.True(t, holds(src, dropped), "the source still holds it, for as long as the source lives")
}

// judgeStub returns fixed scores. Distinct from rerank_test.go's fakeJudge, which
// records what it was asked; here only the reordering matters.
type judgeStub []float64

func (j judgeStub) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	if len(j) < len(passages) {
		return j, nil
	}
	return j[:len(passages)], nil
}
