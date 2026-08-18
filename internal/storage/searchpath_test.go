package storage

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// The test-side entrance to the path. Every test below the door used to call
// s.lexicalHalf(namespace, project, query, pool) — a stage taking a project — and
// there is no such stage now: a question is raised of a corpus, the corpus is bound
// before the question exists, and the derivations take the question.
//
// These helpers raise the question exactly as SearchFilesHybrid does, so a test drives
// the production path rather than a re-implementation of it.

// askProject raises a question of a project and returns it with the corpus it opened
// onto — the corpus, because a test that wants what the ANSWER reads (the term
// coverage, what the cosine retrieval returned) asks the retrieval, as the door does.
func askProject(t testing.TB, s *FSGitStorage, namespace, projectName, phrase string, limit int) (search.Q, *projectCorpus) {
	t.Helper()
	corpus := s.corpusFor(namespace, projectName)
	q, err := search.Ask(corpus, phrase, "content", search.ModeHybrid, limit)
	require.NoError(t, err)
	return q, corpus
}

// termsOf is the term derivation for a project, which is what lexicalHalf's candidate
// return became.
func termsOf(t testing.TB, s *FSGitStorage, namespace, projectName, phrase string) search.C {
	t.Helper()
	q, _ := askProject(t, s, namespace, projectName, phrase, 0)
	c, err := q.ToClex()
	require.NoError(t, err)
	return c
}

// positionOf is where the term derivation placed a document, read out of its own
// candidate. For a path it did not seat it is the zero Chunk, which names nothing —
// the same absence a missing entry has always spelled.
func positionOf(c search.C, path string) document.Chunk {
	for cd := range c.All() {
		if cd.Key() == path {
			return cd.Chunk()
		}
	}
	return document.Chunk{}
}

// searchSeats is how many candidates one retrieval may seat for a question with no
// caller limit. It is READ FROM THE PATH rather than restated here, so a benchmark
// that widens or narrows with the pool moves with it instead of drifting from it.
func searchSeats(t testing.TB, s *FSGitStorage, namespace, projectName string) int {
	t.Helper()
	q, _ := askProject(t, s, namespace, projectName, "seats", 0)
	return q.Seats()
}
