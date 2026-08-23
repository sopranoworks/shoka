package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/recency"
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
	q, err := search.Ask(corpus, phrase, "content", search.ModeHybrid, limit, "", "")
	require.NoError(t, err)
	return q, corpus
}

// termsOf is the term derivation for a project, which is what lexicalHalf's candidate
// return became.
//
// It runs ToCvec first and throws its answer away, because that is the ORDER the door
// runs them in and the order decides what a term candidate can point at: the phrase is
// embedded inside ToCvec, the term retrieval is contained in it, and a retrieval that
// runs before anything embedded has no way to ask which part of a document answers.
// A project with no embedder returns ErrNotEmbedded here, which is the ordinary
// no-embedder state and not a failure — so the error is deliberately not checked.
func termsOf(t testing.TB, s *FSGitStorage, namespace, projectName, phrase string) search.C {
	t.Helper()
	q, _ := askProject(t, s, namespace, projectName, phrase, 0)
	_, _, _ = q.ToCvec(context.Background())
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

// evaluationOf is what the derivation held a document with, read out of its own
// candidate. The set no longer answers a keyed lookup — that was the join the answer
// used to make — so a test that wants one number walks to it, as everything else does.
func evaluationOf(c search.C, path string) float64 {
	for cd := range c.All() {
		if cd.Key() == path {
			return cd.Evaluation()
		}
	}
	return 0
}

// searchSeats is how many ranked rows a question with NO caller limit offers, which under
// the expression
//
//	C = Truncate(RRF(Truncate(MMR(Cvec), limit), Truncate(MMR(Clex), limit)), limit)
//
// is also how many candidates each ranked half hands on and how many the degrade's own set
// holds: `limit` is the only number, so all three are one.
//
// It is READ FROM THE PATH rather than restated here — the path's own exported constant,
// which is the contract's default — so a test moves with the number instead of drifting
// from it. What it no longer reads is a seat count, because there is not one: the field
// held one until 603af47's `poolPerRow` went.
func searchSeats(t testing.TB, s *FSGitStorage, namespace, projectName string) int {
	t.Helper()
	_, _ = askProject(t, s, namespace, projectName, "seats", 0)
	return search.DefaultAdditions
}

// exactSearch is mode:"exact"'s MATCHES alone, of the whole corpus. It exists because
// most tests here have the matches as their subject and not whether the answer stopped
// short; a test whose subject IS the ceiling calls SearchFiles and reads Truncated.
func exactSearch(s *FSGitStorage, ns, proj string, q document.Query, in string) ([]SearchMatch, error) {
	res, err := s.SearchFiles(ns, proj, q.Text(), in, "", "")
	return res.Matches, err
}

// unlandedOrders is the ordering-key lookup for a fixture whose subject is NOT the order:
// every document is treated as not yet landed, which is a position (recency.Unlanded) and
// not a missing value. A test that is about the order supplies its own.
func unlandedOrders(string) recency.Order { return recency.Unlanded() }
