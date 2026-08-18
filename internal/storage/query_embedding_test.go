package storage

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// queryEmbeddingFor names a test's raw query vector as the search's Query, which is
// what the search does at hybrid_search.go the moment the embedder answers. It exists
// so a fixture that used to pass a []float64 changes by one call rather than by a
// rewrite; the text is a constant because these fixtures assert about vectors, not
// about what was asked.
func queryEmbeddingFor(t *testing.T, v []float64) document.Query {
	t.Helper()
	ev, err := vector.New(v)
	require.NoError(t, err)
	q, err := queryEmbedding("the fixture's question", ev)
	require.NoError(t, err)
	return q
}

// diagCosine is the guarded cosine the diagnostic tests used before the layer existed.
// It stays in the tests, and only in the tests: those are exploratory harnesses over
// whatever a live index happens to hold, so "not comparable" genuinely is a number they
// want to skip past rather than an error they want to handle.
//
// Production has no such function any more. vector.Cosine returns an error instead of a
// zero, because on the search path a zero cosine is a real answer and must not also mean
// "these were not comparable".
func diagCosine(a, b []float64) float64 {
	ea, err := vector.New(a)
	if err != nil {
		return 0
	}
	eb, err := vector.New(b)
	if err != nil {
		return 0
	}
	sim, err := vector.Cosine(ea, eb)
	if err != nil {
		return 0
	}
	return sim
}

// textQuery names a test's raw query text as the search's Query — what every caller
// of SearchFiles and the term retrieval does at the door now. The vector is nil: these
// fixtures exercise the string-taking halves, which never read one.
func textQuery(tb testing.TB, text string) document.Query {
	tb.Helper()
	q, err := document.NewQuery(text, nil)
	require.NoError(tb, err)
	return q
}
