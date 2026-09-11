package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/doctime"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// How often step 2 runs, counted rather than claimed.
//
// The rule's first step is free and its second costs a record read, so "how often does
// the second one run" is the whole of what the rule costs. These count it directly: the
// resolution's one read of the record is instrumented, a search is run, and the number is
// asserted against the corpus it was run over.

// countedResolutions reads the store's own step-2 counter, from a baseline taken when the
// test starts. It counts the rule reaching the record, and nothing else.
type countedResolutions struct {
	s    *FSGitStorage
	base int64
}

func countResolutions(t *testing.T, s *FSGitStorage) *countedResolutions {
	t.Helper()
	return &countedResolutions{s: s, base: s.ctRecordReads.Load()}
}

func (c *countedResolutions) count() int { return int(c.s.ctRecordReads.Load() - c.base) }

// resolutionFixture writes n documents containing the same term. dated says whether their
// names carry a date; sameDay puts every dated one on the SAME day, which is the case a
// name cannot decide.
func resolutionFixture(t *testing.T, n int, dated, sameDay bool) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for i := 0; i < n; i++ {
		var p string
		switch {
		case dated && sameDay:
			p = fmt.Sprintf("2026-08-19-doc%03d.md", i)
		case dated:
			p = fmt.Sprintf("2026-%02d-%02d-doc%03d.md", i%12+1, i%28+1, i)
		default:
			p = fmt.Sprintf("doc%03d.md", i)
		}
		_, err := s.Write(context.Background(), "sess", "ns", "proj", p,
			"the beacon is mentioned here and nothing else is", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	markComplete(t, s)
	return s
}

// TestStepTwoRunsOnlyWhereTheNameCannotAnswer measures how often step two runs, and the
// number is the claim.
func TestStepTwoRunsOnlyWhereTheNameCannotAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStepTwoRunsOnlyWhereTheNameCannotAnswer")()
	const docs = 50

	t.Run("a dated corpus", func(t *testing.T) {
		s := resolutionFixture(t, docs, true, false)
		c := countResolutions(t, s)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		require.Equal(t, 0, c.count(),
			"every name carries a distinct date, so step 1 answers for every document and "+
				"the record is never read")
		t.Logf("STEP2 dated corpus: %d record reads for %d documents", c.count(), docs)
	})

	t.Run("an undated corpus", func(t *testing.T) {
		s := resolutionFixture(t, docs, false, false)
		c := countResolutions(t, s)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		require.Positive(t, c.count())
		require.LessOrEqual(t, c.count(), docs,
			"no name can answer, so step 2 runs — but at most ONCE PER DOCUMENT, because a "+
				"reference carries what was resolved (%d reads for %d documents)", c.count(), docs)
		t.Logf("STEP2 undated corpus: %d record reads for %d documents", c.count(), docs)
	})

	t.Run("a same-day corpus", func(t *testing.T) {
		s := resolutionFixture(t, docs, true, true)
		c := countResolutions(t, s)
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
		require.NoError(t, err)
		require.NotEmpty(t, res.Matches)
		require.Positive(t, c.count(), "one day in every name: step 1 cannot order them")
		require.LessOrEqual(t, c.count(), docs,
			"and still at most once per document (%d reads for %d documents)", c.count(), docs)
		t.Logf("STEP2 same-day corpus: %d record reads for %d documents", c.count(), docs)
	})
}

// TestAReferenceIsResolvedOnce is the write-once property, at the type.
func TestAReferenceIsResolvedOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReferenceIsResolvedOnce")()
	f := document.NewFileRef("plain.md")
	_, found, ran := f.Resolved()
	require.False(t, ran, "a fresh reference has not been resolved")
	require.False(t, found)

	first := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	f.Resolve(first, true)
	f.Resolve(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), true)
	got, found, ran := f.Resolved()
	require.True(t, ran)
	require.True(t, found)
	require.True(t, got.Equal(first), "the second call is ignored")

	// A reference whose NAME carries a date is still unresolved: the two facts do not
	// share a field, and carrying one says nothing about the other.
	dated := document.NewFileRef("2026-08-19-note.md")
	d, ok := dated.Date()
	require.True(t, ok)
	require.Equal(t, "2026-08-19", d)
	_, _, ran = dated.Resolved()
	require.False(t, ran)

	// A miss is recorded too, which is what stops it being looked up again.
	miss := document.NewFileRef("miss.md")
	miss.Resolve(time.Time{}, false)
	_, found, ran = miss.Resolved()
	require.True(t, ran)
	require.False(t, found)
}

// TestTheRuleAnswersTheNameFirst pins the two steps at the one function, without a search
// around them.
func TestTheRuleAnswersTheNameFirst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRuleAnswersTheNameFirst")()
	s := resolutionFixture(t, 1, true, false)
	landedAt(t, s, "2026-01-01-doc000.md", time.Date(2011, 5, 6, 7, 8, 9, 0, time.UTC))

	named := document.NewFileRef("2026-01-01-doc000.md")
	require.Equal(t, recency.AtDay("2026-01-01"),
		s.resolveIn("ns", "proj", named, doctime.FromTheName),
		"step 1 answers, and the record — which says 2011 — is not read")
	_, _, ran := named.Resolved()
	require.False(t, ran, "nothing was resolved, so nothing was recorded on the reference")

	require.Equal(t, recency.At(time.Date(2011, 5, 6, 7, 8, 9, 0, time.UTC)),
		s.resolveIn("ns", "proj", named, doctime.ToTheInstant),
		"asked for the instant, the record answers")
	_, found, ran := named.Resolved()
	require.True(t, ran)
	require.True(t, found)

	// A name that says nothing goes to the record at either depth.
	s2 := resolutionFixture(t, 1, false, false)
	landedAt(t, s2, "doc000.md", time.Date(2012, 3, 4, 5, 6, 7, 0, time.UTC))
	plain := document.NewFileRef("doc000.md")
	require.Equal(t, recency.At(time.Date(2012, 3, 4, 5, 6, 7, 0, time.UTC)),
		s2.resolveIn("ns", "proj", plain, doctime.FromTheName))

	// And one nothing can place is unlanded.
	neverLanded(t, s2, "doc000.md")
	require.Equal(t, recency.Unlanded(),
		s2.resolveIn("ns", "proj", document.NewFileRef("doc000.md"), doctime.FromTheName))
}
