package document

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The compile-time half of "Query satisfies HasVector": if the method set drifts,
// this file stops compiling. (The zero-value literal is legal here — the entry
// anchor governs non-test sources only, and this is the assertion's cheapest home.)
var _ HasVector = Query{}

func TestNewQueryRefusesTheQueryThatAsksNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewQueryRefusesTheQueryThatAsksNothing")()
	_, err := NewQuery("", nil)
	require.ErrorIs(t, err, ErrEmptyQuery)
	_, err = NewQuery("", mustVec([]float64{1, 2, 3}))
	require.ErrorIs(t, err, ErrEmptyQuery,
		"a vector does not make an empty question a query; the text is what makes a query a query")
}

func TestAQueryCarriesItsTextAndOptionallyItsVector(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAQueryCarriesItsTextAndOptionallyItsVector")()
	// The no-embedding path's state: a question, not yet embedded. nil is
	// ordinary, spelled once, judged inside vector.Cosine.
	q, err := NewQuery("how are drafts persisted", nil)
	require.NoError(t, err)
	require.Equal(t, "how are drafts persisted", q.Text())
	require.Nil(t, q.Vector())

	// And embedded: the vector is SHARED, never copied — the same object the
	// embedder settled, on the same terms as every other holder.
	v := mustVec([]float64{3, 4})
	q, err = NewQuery("how are drafts persisted", v)
	require.NoError(t, err)
	require.Same(t, v, q.Vector(), "the query's vector must be the embedder's own object, not a copy")
}

// TestCosineOfAQueryAndAChunkBoxesNothing is the point of HasVector being a
// CONSTRAINT: a query on one side and a chunk on the other, compared through the
// one Cosine, with no operand boxed. It is the query-side pin in the shape of
// pkg/vector's TestTheDecodedHeaderDoesNotEscape: zero allocations, asserted, so
// a change that turns the constraint back into a parameter type — or pushes the
// concrete wrapper past the inline budget — fails a test instead of putting two
// heap boxes back on every comparison.
func TestCosineOfAQueryAndAChunkBoxesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCosineOfAQueryAndAChunkBoxesNothing")()
	q, err := NewQuery("the question", mustVec([]float64{1, 2, 2}))
	require.NoError(t, err)
	c, err := NewStoredChunk(NewFileRef("a.md"), 0, Span{}, []Window{{Vec: mustVec([]float64{2, 1, 2})}}, "", false)
	require.NoError(t, err)

	var sim float64
	allocs := testing.AllocsPerRun(100, func() {
		s, cerr := Cosine(q, c)
		if cerr != nil {
			panic(cerr)
		}
		sim = s
	})
	require.Zero(t, allocs,
		"Cosine(query, chunk) allocated; an operand is being boxed and every comparison pays for it")

	// And the number is the one comparison's own: bit-identical to asking
	// vector.Cosine of the two vectors directly.
	want, err := vector.Cosine(q.Vector(), c.Vector())
	require.NoError(t, err)
	require.Equal(t, math.Float64bits(want), math.Float64bits(sim))
}
