package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/recency"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/storage/wal"
)

// markComplete forces the commit-times completeness marker, so a fixture that then edits
// the record is not undone by a backfill running later and re-deriving it from git.
func markComplete(t *testing.T, s *FSGitStorage) {
	t.Helper()
	_, err := s.LastCommitTimes("ns", "proj", []string{"anything.md"})
	require.NoError(t, err)
	cat, cerr := s.catalogFor("ns", "proj")
	require.NoError(t, cerr)
	done, derr := cat.CommitTimesComplete()
	require.NoError(t, derr)
	require.True(t, done, "the marker must be present before a fixture edits the record")
}

// landedAt back-dates a document: it writes the record the commit-land funnel writes and
// then runs that funnel's OWN hook, so the postings end up keyed exactly as they would be
// had the commit landed then. Nothing here derives a key — the fixture supplies an
// instant and the production path does the rest.
func landedAt(t *testing.T, s *FSGitStorage, path string, when time.Time) {
	t.Helper()
	cat, err := s.catalogFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, cat.PutCommitTime(path, when))
	s.indexOrderApply(wal.Entry{Namespace: "ns", Project: "proj", Path: path, Op: "write"})
}

// neverLanded is the other case the record can be in under a complete marker: no record
// at all. It is what a document in the write-to-land window looks like from the read
// side, and what a failed best-effort record write leaves behind.
func neverLanded(t *testing.T, s *FSGitStorage, path string) {
	t.Helper()
	cat, err := s.catalogFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, cat.DropCommitTime(path))
	s.indexOrderApply(wal.Entry{Namespace: "ns", Project: "proj", Path: path, Op: "write"})
}

// rangeFixture writes 31 documents containing the same term. Thirty of them landed across
// three years, ten per year; one has no landed commit at all.
//
// # The filenames disagree with the instants, deliberately
//
// Every document is NAMED for a year the record says it did not land in — a 2024 landing
// is called 2026-…, and so on round the cycle. Before this, the order and the range read
// the basename, so a fixture whose names agreed with its instants could not tell the two
// rules apart. These names are the control: every assertion below is about the RECORD,
// and every one of them would fail if a filename date were being read.
func rangeFixture(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(path, text string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, text, nil)
		require.NoError(t, err)
	}
	const text = "the beacon is mentioned here and nothing else is"
	type landing struct {
		path string
		when time.Time
	}
	var landings []landing
	// landed year -> the year its NAME claims. The two never agree.
	named := map[int]int{2024: 2026, 2025: 2024, 2026: 2025}
	for _, year := range []int{2024, 2025, 2026} {
		for i := 1; i <= 10; i++ {
			p := fmt.Sprintf("%d-06-%02d-note%02d.md", named[year], i, i)
			write(p, text)
			landings = append(landings, landing{p,
				time.Date(year, 6, i, 12, 0, 0, 0, time.UTC)})
		}
	}
	write(neverLandedDoc, text)
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")

	markComplete(t, s)
	for _, l := range landings {
		landedAt(t, s, l.path, l.when)
	}
	neverLanded(t, s, neverLandedDoc)
	return s
}

// neverLandedDoc is named for a date inside every range the fixture asks for, so that
// "it is outside the range" can only be a statement about its missing record.
const neverLandedDoc = "2025-06-15-no-landed-commit.md"

// TestTheRangeBoundsThePostingsWalk is the range's central claim, as a measurement: a
// document outside it is not traversed, not decoded and not scored.
//
// The count is the whole point. A range that FILTERED would decode all thirty-one
// postings and hand back ten; this one decodes ten.
func TestTheRangeBoundsThePostingsWalk(t *testing.T) {
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.IsType(t, &indexTerms{}, src, "this test must measure the postings, not the fallback walk")
	require.Equal(t, 31, src.df("beacon"), "thirty landed documents and one that never landed")

	whole := &countingSource{inner: src}
	for range termStream(whole, qterms, recency.Range{}) {
	}
	require.Equal(t, 31, whole.pulled, "unnarrowed: every posting of the term")

	within, err := search.ParseWithin("2025-01-01", "2025-12-31")
	require.NoError(t, err)
	narrowed := &countingSource{inner: src}
	var got []string
	for h := range termStream(narrowed, qterms, rangeOf(within)) {
		got = append(got, h.Path)
	}
	require.Len(t, got, 10, "the ten documents that LANDED in 2025")
	require.Equal(t, 10, narrowed.pulled,
		"and only their postings were decoded: the range is a key range, not a filter")
	// They are the ten NAMED 2024 — the record decides, and the name is wrong on
	// purpose.
	for _, p := range got {
		d, ok := document.NewFileRef(p).Date()
		require.True(t, ok)
		require.Equal(t, "2024", d[:4], "%s: the name says 2024 and the record says 2025", p)
	}
}

// TestAnUnlandedDocumentIsOutsideEveryRange is the decision about a document with no
// landed commit, pinned. It replaces TestADatelessDocumentIsOutsideEveryRange, whose
// subject — a document whose NAME carries no date — is no longer a category the order
// knows about.
//
// A range asks for the documents of a period. A document with no landed instant is not
// known to be in one, so it is not in it — in the postings walk and in the substring
// walk, by the same comparison rather than by two rules. Unnarrowed, it is ordinary.
func TestAnUnlandedDocumentIsOutsideEveryRange(t *testing.T) {
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	unnarrowed := map[string]bool{}
	for h := range termStream(src, qterms, recency.Range{}) {
		unnarrowed[h.Path] = true
	}
	require.True(t, unnarrowed[neverLandedDoc], "unnarrowed, it is an ordinary document")

	// Every range, including the widest a caller can name and ones with an open end.
	for _, w := range []struct{ from, to string }{
		{"2024-01-01", "2026-12-31"},
		{"", "2026-12-31"},
		{"2024-01-01", ""},
		{recency.EarliestLabel, recency.LatestLabel},
		{"", ""},
	} {
		within, err := search.ParseWithin(w.from, w.to)
		require.NoError(t, err)
		seen := map[string]bool{}
		for h := range termStream(src, qterms, rangeOf(within)) {
			seen[h.Path] = true
		}
		if !within.Set() {
			require.True(t, seen[neverLandedDoc], "the unset range is the whole corpus")
			continue
		}
		require.False(t, seen[neverLandedDoc],
			"from=%q to=%q: a document with no landed commit is in no range", w.from, w.to)
	}

	// The substring walk says the same thing, and it is the same comparison rather than
	// a second rule.
	q, qerr := document.NewQuery("beacon", nil)
	require.NoError(t, qerr)
	within, err := search.ParseWithin("2024-01-01", "2026-12-31")
	require.NoError(t, err)
	res, err := s.SearchFiles("ns", "proj", q, "content", within)
	require.NoError(t, err)
	for _, m := range res.Matches {
		require.NotEqual(t, neverLandedDoc, m.Path)
	}
	require.Len(t, res.Matches, 30)
}

// TestAnUnlandedDocumentSortsFirst is the other half of that decision: where such a
// document SITS. It replaces TestADatelessDocumentSortsLast, and it inverts it, because
// the fact inverted — "this document does not name a date" is not "this document has not
// arrived yet".
func TestAnUnlandedDocumentSortsFirst(t *testing.T) {
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	var order []string
	for h := range termStream(src, qterms, recency.Range{}) {
		order = append(order, h.Path)
	}
	require.Len(t, order, 31)
	require.Equal(t, neverLandedDoc, order[0],
		"a document whose commit has not landed is the newest thing in the corpus")
	// And the rest descend by LANDED instant, which the names contradict.
	require.Equal(t, "2025-06-10-note10.md", order[1], "the newest landing is named 2025")
	require.Equal(t, "2026-06-01-note01.md", order[len(order)-1], "the oldest landing is named 2026")
}

// TestANarrowedSearchNarrowsTheWholeAnswer is the range at the door: every derivation
// reads it, so no half can return what another excluded.
func TestANarrowedSearchNarrowsTheWholeAnswer(t *testing.T) {
	s := rangeFixture(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 50,
		"2026-01-01", "2026-12-31")
	require.NoError(t, err)
	require.NotEmpty(t, res.Matches)
	for _, m := range res.Matches {
		d, ok := document.NewFileRef(m.Path).Date()
		require.True(t, ok)
		require.Equal(t, "2025", d[:4], "%s: the documents that LANDED in 2026 are named 2025", m.Path)
	}
	require.Len(t, res.Matches, 10)
}

// TestAnInvalidRangeIsRefused: a mistyped date is REFUSED and not ignored. A caller that
// got the whole corpus back would be reading an answer to a different question.
func TestAnInvalidRangeIsRefused(t *testing.T) {
	s := rangeFixture(t)
	for _, c := range []struct{ from, to string }{
		{"2026-13-01", ""},
		{"", "not-a-date"},
		{"2026/01/01", ""},
		{"2026-12-31", "2026-01-01"}, // crossed
	} {
		_, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, c.from, c.to)
		require.ErrorIs(t, err, search.ErrDateRange, "from=%q to=%q", c.from, c.to)

		_, werr := search.ParseWithin(c.from, c.to)
		require.ErrorIs(t, werr, search.ErrDateRange)
	}
}

// TestACutAnswerSaysItWasCut: an answer that STOPPED must not look like one that ENDED.
// It is the whole difference between "these are the matches" and "these are two hundred
// of the matches".
func TestACutAnswerSaysItWasCut(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const many = search.PhraseSeats + 25
	for i := 0; i < many; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("2026-08-%02d-doc%04d.md", i%28+1, i),
			"the beacon is mentioned here and nothing else is", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(120*time.Second), "WAL drain")
	// A handful land on one distant day, so a narrowed search has something to find and
	// room to find it in.
	markComplete(t, s)
	for i := 0; i < 3; i++ {
		landedAt(t, s, fmt.Sprintf("2026-08-%02d-doc%04d.md", i%28+1, i),
			time.Date(2001, 3, 4, 5, 6, 7, 0, time.UTC))
	}

	q, qerr := document.NewQuery("beacon", nil)
	require.NoError(t, qerr)

	cut, err := s.SearchFiles("ns", "proj", q, "content", search.Within{})
	require.NoError(t, err)
	require.Len(t, cut.Matches, search.PhraseSeats)
	require.True(t, cut.Truncated, "exact mode: the walk had more than the answer holds")

	hy, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.True(t, hy.Truncated, "hybrid: the same walk, the same ceiling, the same fact")

	// And an answer that ENDED says nothing, which is what makes the mark worth reading.
	whole, err := s.SearchFiles("ns", "proj", q, "content", mustWithin(t, "2001-03-01", "2001-03-31"))
	require.NoError(t, err)
	require.Len(t, whole.Matches, 3)
	require.False(t, whole.Truncated, "a narrowed search that fits is not cut")

	hyNarrow, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10,
		"2001-03-01", "2001-03-31")
	require.NoError(t, err)
	require.False(t, hyNarrow.Truncated, "and narrowing is the move the mark exists to prompt")
}

func mustWithin(t *testing.T, from, to string) search.Within {
	t.Helper()
	w, err := search.ParseWithin(from, to)
	require.NoError(t, err)
	return w
}
