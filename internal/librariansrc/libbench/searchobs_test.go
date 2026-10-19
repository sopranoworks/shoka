package libbench

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestSearchObserver_ForwardsEveryOptionalCapability.
//
// The observer forgot LexicalCoverage once, and every search in the planted matrix
// recorded "unmeasurable" as a result — indistinguishable from a corpus with no lexical
// half. With a refusal now wired to that signal, the same omission would make a wrapped
// corpus look uncoverable rather than merely unmeasured. Nothing in the type system
// catches it, so it is caught here: this fails if a capability stops being forwarded.
func TestSearchObserver_ForwardsEveryOptionalCapability(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchObserver_ForwardsEveryOptionalCapability")()
	var o librarian.Corpus = &searchObserver{}

	_, isCoverage := o.(librarian.LexicalCoverage)
	require.True(t, isCoverage,
		"LexicalCoverage: dropping it makes every wrapped search unmeasurable, which with a "+
			"refusal wired is worse than merely unmeasured")
}

// stubCorpus returns a fixed hit list, so the observer's bookkeeping is the only thing under
// test.
type stubCorpus struct {
	paths [][]string
	docs  []string // the project's set, for the wrappers' forwarding pin
}

func (s *stubCorpus) Search(_ context.Context, _ string, _ int) ([]librarian.Hit, error) {
	if len(s.paths) == 0 {
		return nil, nil
	}
	next := s.paths[0]
	s.paths = s.paths[1:]
	hits := make([]librarian.Hit, 0, len(next))
	for _, p := range next {
		hits = append(hits, librarian.Hit{Path: p})
	}
	return hits, nil
}

func (s *stubCorpus) Read(context.Context, string, int, int) ([]byte, error) { return nil, nil }
func (s *stubCorpus) List(context.Context, string) ([]librarian.Entry, error) {
	return nil, nil
}

// TestSearchObserver_RecordsEachSearchsQueryAndRanks — the per-search record is what makes
// "the model wrote its own query" checkable (2026-08-12 directive "rank check under sweep").
//
// Two properties, and the second is the one a summary cannot give: the QUERY TEXT is the
// model's, per search; and a document's position is recorded PER SEARCH, so a question whose
// searches disagree is visible rather than collapsed into its best value.
func TestSearchObserver_RecordsEachSearchsQueryAndRanks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchObserver_RecordsEachSearchsQueryAndRanks")()
	stub := &stubCorpus{paths: [][]string{
		{"a.md", "comp.md", "b.md"}, // complement 2nd
		{"comp.md", "a.md"},         // complement 1st
		{"a.md", "b.md"},            // complement absent
	}}
	o := newSearchObserver(stub, nil, "ns", "proj").
		watchPaths(map[string]string{"comp.md": "complement", "a.md": "group"})

	for _, q := range []string{"first query", "second query", "third query"} {
		_, err := o.Search(context.Background(), q, 30)
		require.NoError(t, err)
	}

	events := o.Events()
	require.Len(t, events, 3)
	require.Equal(t, "first query", events[0].Query)
	require.Equal(t, "second query", events[1].Query)
	require.Equal(t, "third query", events[2].Query)

	require.Equal(t, 2, events[0].Ranks["complement"])
	require.Equal(t, 1, events[1].Ranks["complement"])
	_, present := events[2].Ranks["complement"]
	require.False(t, present, "a document the search did not return has no rank in it")
	require.Equal(t, 1, events[2].Ranks["group"])

	// The reduction the report uses is the BEST across searches, and it must be the best of
	// exactly these values.
	require.Equal(t, 1, o.bestRank("complement"))
	require.Equal(t, 3, o.searchCount())
}

func (c *stubCorpus) Identify(_ context.Context, fragment string, hints librarian.Hints) ([]string, error) {
	var m []string
	for _, d := range c.docs {
		if d != fragment && strings.HasSuffix(d, fragment) {
			m = append(m, d)
		}
	}
	// The producer states its order, as Catalog.EndingWith does: sorted by full path.
	sort.Strings(m)
	return hints.Narrow(m), nil
}

// TestEveryWrapperOnTheProductionPathForwardsTheQuestion pins, by behaviour, what the port
// already enforces at compile time: Identify is part of librarian.Corpus, and the two wrappers
// the bench puts around the production corpus hand back the INNER corpus's answer — with the
// hints it was given — not an empty one. A wrapper that answered with nothing would turn
// every shortened name into an absence.
func TestEveryWrapperOnTheProductionPathForwardsTheQuestion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryWrapperOnTheProductionPathForwardsTheQuestion")()
	inner := &stubCorpus{docs: []string{"reports/2026-07-22-gityard-note-009.md", "archive/2026-07-22-gityard-note-009.md", "reports/x.md"}}
	for name, c := range map[string]librarian.Corpus{
		"searchObserver": newSearchObserver(inner, nil, "ns", "proj"),
		"timedCorpus":    &timedCorpus{inner: inner, rec: newPhaseRecorder()},
	} {
		got, err := c.Identify(context.Background(), "note-009.md", librarian.Hints{})
		require.NoError(t, err, name)
		require.Equal(t, []string{"archive/2026-07-22-gityard-note-009.md", "reports/2026-07-22-gityard-note-009.md"}, got, name)
		got, err = c.Identify(context.Background(), "note-009.md", librarian.Hints{Named: []string{"reports/x.md"}})
		require.NoError(t, err, name)
		require.Equal(t, []string{"reports/2026-07-22-gityard-note-009.md"}, got, name+" with a hint")
	}
}
