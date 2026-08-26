package storage

// `principles/gate-test-acceptance.md` §11: stop-word filtering does NOT use a hardcoded
// word list.
//
// # What it was written after
//
// Commit `819105e` added one — a `map[string]bool` literal of 34 English function words,
// with `filterStopWords` dropping every query term that matched, and a "fuzzy tolerance"
// beside it that allowed one content word to miss. It was added to make a model pass a
// gate: the reverting report (`reports/progress/2026-07-07-investigate-stopwords-complete.md`)
// records that removing it returned qwen3.5-9b's miss rate to what it had been. It was
// reverted as `d9260e1` and the criterion was written so it would not come back.
//
// # Why a list is the wrong shape, in one sentence
//
// A word carries no information in a corpus where it is everywhere and carries a great
// deal in one where it is not, and a list decided in advance cannot know which corpus it
// is in. "Shoka" is in 423 of 425 documents of one real project; "an" is the most
// informative term of nf-poor-rank's question. This tree does the same job with df — terms
// are STREAMED in idf order and the seats fill (lexical.go's termStream: "No threshold on
// df, no stop-word list, no special case") — which is scale-free and needs no vocabulary.
//
// # Why this is a test and not a grep
//
// A grep for `stopWords` passes the day someone writes `commonTerms`. What must stay true
// is that no query term is DROPPED for being a common English word, and that is a fact
// about behaviour: it goes red on any list, under any name, wherever it is applied.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// revertedStopWords is 819105e's list verbatim, so this test asks about exactly the
// filtering that was removed rather than about a paraphrase of it.
var revertedStopWords = []string{
	"a", "an", "the",
	"is", "are", "was", "were",
	"be", "been", "being",
	"do", "does", "did",
	"have", "has", "had",
	"to", "of", "in", "for", "on",
	"by", "at", "from", "with",
	"and", "or", "not",
	"how", "when", "where", "what", "which",
	"who", "why",
	"it", "its", "this", "that",
}

// TestNoQueryTermIsDroppedForBeingACommonWord is the standing §11 check.
func TestNoQueryTermIsDroppedForBeingACommonWord(t *testing.T) {
	// A corpus that uses every one of them, so "the term is absent" cannot be confused
	// with "the term was filtered".
	body := "# Note\n\n" + strings.Join(revertedStopWords, " ") + "\n\nThe scheduler retries a failed job.\n"
	s := idfProject(t, map[string]string{
		"a.md": body,
		"b.md": "# Other\n\n" + strings.Join(revertedStopWords, " ") + "\n\nUnrelated material.\n",
	})

	query := strings.Join(revertedStopWords, " ")
	terms, err := s.QueryTermStats("ns", "proj", query)
	require.NoError(t, err)

	got := map[string]bool{}
	for _, tm := range terms {
		got[tm.Term] = true
		assert.Truef(t, tm.Present, "term %q is in both documents and the statistics say it is absent", tm.Term)
	}
	for _, w := range revertedStopWords {
		assert.Truef(t, got[w],
			"the query term %q never reached the term statistics: something between the query and the "+
				"index is dropping words by name, which is what 819105e did and d9260e1 reverted", w)
	}
	require.Lenf(t, terms, len(revertedStopWords),
		"the query has %d distinct terms and the statistics report %d", len(revertedStopWords), len(terms))
}

// TestACommonWordStillFindsTheDocumentThatHasIt is the other half: not merely that the term
// survives into the statistics, but that a search on nothing but function words still
// retrieves. A filter applied later — in the searcher rather than the tokenizer — would
// pass the test above and fail this one.
func TestACommonWordStillFindsTheDocumentThatHasIt(t *testing.T) {
	s := idfProject(t, map[string]string{
		"has.md": "# Has\n\nWhat is this for, and how does it work?\n",
		"not.md": "# Not\n\nBeekeeping notes; orchard rotation; kiln temperatures.\n",
	})
	terms, err := s.QueryTermStats("ns", "proj", "what is this for")
	require.NoError(t, err)
	require.Len(t, terms, 4)
	for _, tm := range terms {
		assert.Truef(t, tm.Present, "%q is in has.md and the statistics say it is absent", tm.Term)
		assert.Equalf(t, 1, tm.DF, "%q is in exactly one of the two documents", tm.Term)
	}
}
