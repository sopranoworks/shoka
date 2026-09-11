package storage

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Why ranking coverage by informativeness cannot work (2026-08-08).
//
// The proposal was to avoid a threshold by COMPARING a query's own terms: order them by idf
// and ask whether the most informative one is present. "shoka kubernetes" would then be
// uncovered, because kubernetes carries the information and shoka (423 of 425 documents)
// carries none.
//
// It is dead, and these pin the reason so it is not proposed again. idf is a monotone
// decreasing function of df, so EVERY ABSENT TERM SHARES THE SAME MAXIMAL IDF — there is no
// ordering among them to exploit. The top-ranked term is therefore absent whenever any term
// is absent, and "is the most informative term present?" is exactly "are ALL terms present?",
// which is the rule already ruled out for firing on almost every real query.
//
// Measured consequence on the planted matrix: 5 of 5 answerable questions would be refused,
// because an ordinary English question contains function words ("does", "how", "many") that
// a small planted corpus happens not to use. nf-poor-rank's own top-ranked term this way is
// "an" — but only because "an" is absent (df 0) and ties every other absent term at the same
// maximal idf; the term that actually carries that case is "before", df 1 of 101 (open.md
// item ED).

func idfProject(t *testing.T, docs map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range docs {
		nsWrite(t, s, "ns", "proj", p, body)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// TestRankedTerms_EveryAbsentTermTiesAtTheTop is the finding. It is arithmetic, not a
// property of any corpus: df = 0 gives the same idf for every term, so ordering by
// informativeness cannot separate a meaningful missing word from a missing stopword.
func TestRankedTerms_EveryAbsentTermTiesAtTheTop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankedTerms_EveryAbsentTermTiesAtTheTop")()
	s := idfProject(t, map[string]string{
		"a.md": "Shoka stores documents and serves them.",
		"b.md": "Shoka has a web UI.",
	})
	terms, err := s.QueryTermStats("ns", "proj", "an unresponsive kubernetes shoka")
	require.NoError(t, err)
	require.Len(t, terms, 4)

	// The three absent terms are indistinguishable by idf.
	absent := terms[:3]
	for _, tm := range absent {
		assert.False(t, tm.Present)
		assert.Equal(t, absent[0].IDF, tm.IDF,
			"every absent term has the same idf — there is no ordering among them")
	}
	assert.Equal(t, []string{"an", "kubernetes", "unresponsive"},
		[]string{absent[0].Term, absent[1].Term, absent[2].Term},
		"so the tie-break decides, and it is alphabetical: the stopword outranks the noun")

	assert.True(t, terms[3].Present, "the only present term ranks last")
	assert.Equal(t, "shoka", terms[3].Term)
}

// TestRankedTerms_TopPresentIsAllPresent: the rule collapses into one already rejected.
func TestRankedTerms_TopPresentIsAllPresent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankedTerms_TopPresentIsAllPresent")()
	s := idfProject(t, map[string]string{"a.md": "Shoka stores documents."})
	for _, q := range []string{
		"shoka kubernetes", "kubernetes shoka", "shoka documents helm", "shoka documents",
		"helm kubernetes", "shoka",
	} {
		terms, err := s.QueryTermStats("ns", "proj", q)
		require.NoError(t, err)
		require.NotEmpty(t, terms)
		allPresent := true
		for _, tm := range terms {
			if !tm.Present {
				allPresent = false
			}
		}
		assert.Equal(t, allPresent, terms[0].Present,
			"%q: 'top term present' and 'all terms present' are the same predicate", q)
	}
}

// TestRankedTerms_OrderingIsDeterministic: a refusal has to be reproducible from its own
// trace, so the order must not depend on map iteration.
func TestRankedTerms_OrderingIsDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankedTerms_OrderingIsDeterministic")()
	s := idfProject(t, map[string]string{
		"a.md": "alpha beta gamma delta", "b.md": "alpha beta", "c.md": "alpha",
	})
	first, err := s.QueryTermStats("ns", "proj", "delta gamma beta alpha epsilon zeta")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		again, aerr := s.QueryTermStats("ns", "proj", "delta gamma beta alpha epsilon zeta")
		require.NoError(t, aerr)
		assert.Equal(t, first, again)
	}
	// And it is genuinely by informativeness where df differs: alpha is in every document.
	assert.Equal(t, "alpha", first[len(first)-1].Term, "the most common term ranks last")
}

// TestRankedTerms_UsesTheSharedTokenizer: no second splitter, here either.
func TestRankedTerms_UsesTheSharedTokenizer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankedTerms_UsesTheSharedTokenizer")()
	s := idfProject(t, map[string]string{"a.md": "The handler agent runs per order."})
	terms, err := s.QueryTermStats("ns", "proj", "handler_agent")
	require.NoError(t, err)
	require.Len(t, terms, 2, "the underscore splits exactly as it does at indexing time")
	for _, tm := range terms {
		assert.True(t, tm.Present)
	}
}
