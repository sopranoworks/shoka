package storage

import (
	"context"
	"fmt"
	"iter"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// countingSource wraps a term source and records what was pulled out of it. It changes
// no answer: every method delegates.
//
// Counting the pulls IS counting the decodes. index.LexStream decodes one posting per
// iteration of its cursor loop and yields it immediately, and the loop returns the moment
// a consumer stops taking — so a posting that was never yielded was never decoded, and a
// posting that was yielded was decoded exactly once.
type countingSource struct {
	inner   termSource
	pulled  int
	lookups int
}

func (c *countingSource) corpus() (int, float64) { return c.inner.corpus() }
func (c *countingSource) df(term string) int     { return c.inner.df(term) }

func (c *countingSource) postings(terms []string, order, path string) map[string]termPosting {
	c.lookups++
	return c.inner.postings(terms, order, path)
}

func (c *countingSource) stream(term string, qterms []string, within recency.Range) iter.Seq2[termPosting, func() map[string]termPosting] {
	return func(yield func(termPosting, func() map[string]termPosting) bool) {
		for p, rest := range c.inner.stream(term, qterms, within) {
			c.pulled++
			if !yield(p, rest) {
				return
			}
		}
	}
}

// termFixture writes n documents, all containing the same term, through the normal write
// path — so the statistics are there because Write put them there.
func termFixture(t *testing.T, n int, body func(i int) (string, string)) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for i := 0; i < n; i++ {
		path, text := body(i)
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, text, nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	return s
}

// TestTheTermStreamDecodesOnlyWhatIsSeated measures the claim that, for a term present
// in EVERY document of the corpus, the number of documents whose postings are decoded is
// the seats and not the corpus.
//
// The fixture is deliberately several times the seats, and the term is in all of it. A
// retrieval that built its population and then truncated would decode every one of them;
// this one decodes what it was pulled for.
func TestTheTermStreamDecodesOnlyWhatIsSeated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTermStreamDecodesOnlyWhatIsSeated")()
	const docs = 200
	s := termFixture(t, docs, func(i int) (string, string) {
		return fmt.Sprintf("2026-08-%02d-doc%03d.md", i%28+1, i),
			"the beacon is mentioned here, and nothing else is"
	})

	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.IsType(t, &indexTerms{}, src, "this test must measure the postings, not the fallback walk")
	require.Equal(t, docs, src.df("beacon"), "the term really is in every document")

	counted := &countingSource{inner: src}
	seats := searchSeats(t, s, "ns", "proj")

	taken := 0
	for range termStream(counted, qterms, recency.Range{}) {
		taken++
		if taken == seats {
			break
		}
	}

	require.Equal(t, seats, taken)
	require.Equal(t, seats, counted.pulled,
		"the stream is pulled once per document taken; the corpus is %d", docs)
	require.Less(t, counted.pulled, docs/2,
		"and the work is a function of the seats, not of the corpus")
}

// TestARareTermIsStillRetrievedUnderTheSeats pins that a term in exactly one document,
// and a term in exactly two, are retrieved with a corpus many times the seats standing
// between them and the answer — because the terms are streamed MOST INFORMATIVE FIRST, so
// a rare one is offered before a term that occurs everywhere gets to offer anything.
//
// It would fail if the seats bounded a stream that arrived in any other order.
func TestARareTermIsStillRetrievedUnderTheSeats(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARareTermIsStillRetrievedUnderTheSeats")()
	const docs = 200
	s := termFixture(t, docs, func(i int) (string, string) {
		text := "the beacon is mentioned here, and nothing else is"
		switch i {
		case 0:
			text += " lantern" // exactly one document
		case 1, 2:
			text += " capstan" // exactly two
		}
		return fmt.Sprintf("2026-08-%02d-doc%03d.md", i%28+1, i), text
	})

	qterms := lexicalTokens("beacon lantern capstan")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.Equal(t, docs, src.df("beacon"))
	require.Equal(t, 1, src.df("lantern"))
	require.Equal(t, 2, src.df("capstan"))

	seats := searchSeats(t, s, "ns", "proj")
	got := map[string]bool{}
	taken := 0
	for h := range termStream(src, qterms, recency.Range{}) {
		got[h.Path] = true
		taken++
		if taken == seats {
			break
		}
	}
	require.Equal(t, seats, taken)

	require.True(t, got["2026-08-01-doc000.md"], "the term in one document is retrieved")
	require.True(t, got["2026-08-02-doc001.md"], "and both documents of the term in two")
	require.True(t, got["2026-08-03-doc002.md"])
}

// TestATermsDocumentsArriveNewestFirst is the property at the seam that decides an
// answer: under a term that carries no information the scores are flat, so the ORDER is
// the result, and the order is the rule's — the date in the name when the name carries
// one, and the landed instant only when it does not.
//
// The fixture makes the name and the landing disagree, and the NAME must win: every
// document here carries a date, so step 1 answers and the record is never read. The path
// order ascends a…d with the names; the landings descend against them. A retrieval that
// ordered by the record would come back in exactly the reverse of what this asserts.
func TestATermsDocumentsArriveNewestFirst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATermsDocumentsArriveNewestFirst")()
	s := termFixture(t, 4, func(i int) (string, string) {
		dates := []string{"2020-01-01", "2022-01-01", "2024-01-01", "2026-01-01"}
		names := []string{"a", "b", "c", "d"}
		return dates[i] + "-" + names[i] + ".md", "the beacon and nothing else"
	})
	markComplete(t, s)
	// Landed newest-to-oldest in path order — the exact reverse of the names.
	landings := []struct {
		path string
		when time.Time
	}{
		{"2020-01-01-a.md", time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"2022-01-01-b.md", time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"2024-01-01-c.md", time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"2026-01-01-d.md", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, l := range landings {
		landedAt(t, s, l.path, l.when)
	}

	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	var got []string
	for h := range termStream(src, qterms, recency.Range{}) {
		got = append(got, h.Path)
	}
	require.Equal(t, []string{
		"2026-01-01-d.md",
		"2024-01-01-c.md",
		"2022-01-01-b.md",
		"2020-01-01-a.md",
	}, got, "newest NAME first; the landings are the exact reverse of this")

	// And the fallback walk reproduces the postings' order rather than holding a second
	// opinion about it — it asks the same rule the same question.
	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	walked, err := buildLexicalStats(projectPath, func(rel string) recency.Order {
		return s.orderOf("ns", "proj", rel)
	})
	require.NoError(t, err)
	var walkedOrder []string
	for h := range termStream(walked, qterms, recency.Range{}) {
		walkedOrder = append(walkedOrder, h.Path)
	}
	require.Equal(t, got, walkedOrder)
}

// TestADocumentTheNameCannotPlaceIsOrderedByItsLanding is the rule's second step at the
// same seam: the documents whose names say nothing are ordered among themselves, and
// against the named ones, by when they landed.
func TestADocumentTheNameCannotPlaceIsOrderedByItsLanding(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentTheNameCannotPlaceIsOrderedByItsLanding")()
	s := termFixture(t, 3, func(i int) (string, string) {
		names := []string{"alpha.md", "bravo.md", "2025-01-01-named.md"}
		return names[i], "the beacon and nothing else"
	})
	markComplete(t, s)
	// bravo landed after alpha, and both after the day the named document claims.
	landedAt(t, s, "alpha.md", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	landedAt(t, s, "bravo.md", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	landedAt(t, s, "2025-01-01-named.md", time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC))

	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	var got []string
	for h := range termStream(src, qterms, recency.Range{}) {
		got = append(got, h.Path)
	}
	require.Equal(t, []string{"bravo.md", "alpha.md", "2025-01-01-named.md"}, got,
		"the two the name cannot place are ordered by the record; the named one by its name, "+
			"which is why the newest LANDING of the three is last")
}

// The rule for a document whose NAME carries no date used to live here
// (TestADatelessDocumentSortsLast: such a document was the oldest, so a corpus that dates
// its documents was not crowded out by one that does not). There is no such rule any
// more, because the order does not read a name: a document with no date in its name has a
// landed instant like any other and sits where that instant puts it. The case that
// replaced it — a document with no landed COMMIT — is pinned by
// TestAnUnlandedDocumentSortsFirst and TestAnUnlandedDocumentIsOutsideEveryRange
// (within_test.go), and it sorts FIRST.

// TestThePostingsRebuildRecomputesNoVector shows, rather than asserts in prose, that
// the upgrade recomputes no vector: the schema bump that the new posting key forces makes
// the sweep recreate and rebuild the index, and that rebuild is a walk and a
// retokenisation. It embeds nothing.
//
// The embedder counts its calls, so a rebuild that touched it would be visible; and the
// vector store's records are compared before and after, so a rebuild that rewrote them
// would be too.
func TestThePostingsRebuildRecomputesNoVector(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThePostingsRebuildRecomputesNoVector")()
	e := &chunkEmbedder{markers: []string{"beacon", "harbour"}}
	s := chunkProject(t, e, map[string]string{
		"2026-01-01-a.md": "# title\n\nthe beacon was rebuilt\n\n# more\n\nthe harbour with it\n",
		"2025-01-01-b.md": "# title\n\nthe harbour wall\n\n# more\n\nand the beacon again\n",
	})
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	chunkIndex(t, s, e, "2026-01-01-a.md", [][2]int{{0, 3}, {3, 6}},
		[]string{"the beacon was rebuilt", "the harbour with it"})
	chunkIndex(t, s, e, "2025-01-01-b.md", [][2]int{{0, 3}, {3, 6}},
		[]string{"the harbour wall", "and the beacon again"})
	s.concludeVectorPass("ns", "proj", 0, 0)

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st, "the fixture must really have vectors")
	before := map[string][]document.Chunk{}
	for _, p := range []string{"2026-01-01-a.md", "2025-01-01-b.md"} {
		cs, err := st.FileChunks(p)
		require.NoError(t, err)
		require.NotEmpty(t, cs, "%s must be embedded", p)
		before[p] = cs
	}
	embedsBefore := e.calls
	require.Positive(t, embedsBefore, "the fixture must really have embedded")

	// The state a version-4 store is in after the bump: no index at all, which is what
	// Open reports for a schema mismatch and what reconcileIndex repairs.
	s.removeIndexFile("ns", "proj")
	require.Nil(t, s.indexForRead("ns", "proj"))
	s.reconcileIndex("ns", "proj")

	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix, "the sweep rebuilt the index")
	src := s.termSourceFor("ns", "proj", lexicalTokens("beacon"))
	require.IsType(t, &indexTerms{}, src, "and the postings answer again")
	require.Equal(t, 2, src.df("beacon"))

	require.Equal(t, embedsBefore, e.calls,
		"a postings rebuild is a walk and a retokenisation; it embeds nothing")
	after := s.vectorForRead("ns", "proj")
	require.NotNil(t, after)
	for p, want := range before {
		got, err := after.FileChunks(p)
		require.NoError(t, err)
		require.Len(t, got, len(want), "%s: the stored parts are untouched", p)
		for i := range want {
			require.Equal(t, want[i].Span(), got[i].Span(), "%s part %d", p, i)
			require.Equal(t, want[i].Vector().Values(), got[i].Vector().Values(),
				"%s part %d: the vector is the one that was stored", p, i)
		}
	}
}
