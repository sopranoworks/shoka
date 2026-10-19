package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// rangeFixture writes 32 documents containing the same term, one per case of the rule.
//
// Thirty carry a date in their NAME, and every one of them is named for a year the record
// says it did NOT land in — a 2024 landing is called 2026-…, and so on round the cycle.
// They are the rule's FIRST step: the name answers, for free, and the record is never
// read for them. That the names disagree with the landings is what makes the assertions
// below statements about which step ran rather than coincidences.
//
// One carries no date in its name and DID land: undatedLandedDoc, in a fourth year no
// name mentions. It is the rule's second step, case one — the name cannot answer, so the
// record does.
//
// One carries no date in its name and has no record at all: neverLandedDoc. Nothing can
// place it, which is recency's unlanded case.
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
	write(undatedLandedDoc, text)
	write(neverLandedDoc, text)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	markComplete(t, s)
	for _, l := range landings {
		landedAt(t, s, l.path, l.when)
	}
	landedAt(t, s, undatedLandedDoc, time.Date(2027, 3, 4, 5, 6, 7, 0, time.UTC))
	neverLanded(t, s, neverLandedDoc)
	return s
}

// undatedLandedDoc names no date and landed in a year no NAME in the fixture mentions, so
// a range over that year can only have found it through the record.
const undatedLandedDoc = "undated-but-landed.md"

// neverLandedDoc names no date and has no record: nothing can place it.
const neverLandedDoc = "no-landed-commit.md"

// TestTheRangeBoundsThePostingsWalk is the range's central claim, as a measurement: a
// document outside it is not traversed, not decoded and not scored — and it is also where
// the rule's two steps are visible side by side, because the fixture's names and landings
// deliberately disagree.
func TestTheRangeBoundsThePostingsWalk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRangeBoundsThePostingsWalk")()
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.IsType(t, &indexTerms{}, src, "this test must measure the postings, not the fallback walk")
	require.Equal(t, 32, src.df("beacon"), "thirty named, one undated that landed, one that did not")

	whole := &countingSource{inner: src}
	for range termStream(whole, qterms, recency.Range{}) {
	}
	require.Equal(t, 32, whole.pulled, "unnarrowed: every posting of the term")

	// Step 1. A year that ten documents NAME — and that none of them landed in.
	narrowed := &countingSource{inner: src}
	var got []string
	for h := range termStream(narrowed, qterms, rangeOf(mustWithin(t, "2025-01-01", "2025-12-31"))) {
		got = append(got, h.Path)
	}
	require.Len(t, got, 10, "the ten documents NAMED 2025")
	require.Equal(t, 10, narrowed.pulled,
		"and only their postings were decoded: the range is a key range, not a filter")
	for _, p := range got {
		d, ok := document.NewFileRef(p).Date()
		require.True(t, ok)
		require.Equal(t, "2025", d[:4], "%s: the name decides, and it landed in 2026", p)
	}

	// Step 2. A year no NAME mentions, in which exactly one document landed — and it
	// is the one whose name cannot answer.
	deep := &countingSource{inner: src}
	var byRecord []string
	for h := range termStream(deep, qterms, rangeOf(mustWithin(t, "2027-01-01", "2027-12-31"))) {
		byRecord = append(byRecord, h.Path)
	}
	require.Equal(t, []string{undatedLandedDoc}, byRecord,
		"a document whose name says nothing is placed by the record")
	require.Equal(t, 1, deep.pulled)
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
	defer testspan.Open(t, testspan.Assert, "TestAnUnlandedDocumentIsOutsideEveryRange")()
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	unnarrowed := map[string]bool{}
	for h := range termStream(src, qterms, recency.Range{}) {
		unnarrowed[h.Path] = true
	}
	require.True(t, unnarrowed[neverLandedDoc], "unnarrowed, it is an ordinary document")
	require.True(t, unnarrowed[undatedLandedDoc])

	// Every range, including the widest a caller can name and ones with an open end.
	for _, w := range []struct{ from, to string }{
		{"2024-01-01", "2027-12-31"},
		{"", "2027-12-31"},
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
	res, err := s.SearchFiles("ns", "proj", "beacon", "content", "2024-01-01", "2027-12-31")
	require.NoError(t, err)
	for _, m := range res.Matches {
		require.NotEqual(t, neverLandedDoc, m.Path)
	}
	require.Len(t, res.Matches, 31, "the thirty named documents and the undated one that landed")
}

// TestAnUnlandedDocumentSortsFirst is the other half of that decision: where such a
// document SITS. Nothing can place it, and a document nothing can place is the newest
// thing in the corpus, because in a healthy store the only way to be in that state is to
// have just been written.
func TestAnUnlandedDocumentSortsFirst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnlandedDocumentSortsFirst")()
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	var order []string
	for h := range termStream(src, qterms, recency.Range{}) {
		order = append(order, h.Path)
	}
	require.Len(t, order, 32)
	require.Equal(t, neverLandedDoc, order[0],
		"a document nothing can place is the newest thing in the corpus")
	require.Equal(t, undatedLandedDoc, order[1],
		"then the one the RECORD places in 2027, ahead of every document NAMED 2026")
	require.Equal(t, "2026-06-10-note10.md", order[2],
		"and the named documents descend by the date in their NAME, not by their landing")
	require.Equal(t, "2024-06-01-note01.md", order[len(order)-1])
}

// TestANarrowedSearchNarrowsTheWholeAnswer is the range at the door: every derivation
// reads it, so no half can return what another excluded.
func TestANarrowedSearchNarrowsTheWholeAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANarrowedSearchNarrowsTheWholeAnswer")()
	s := rangeFixture(t)
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 50,
		"2026-01-01", "2026-12-31")
	require.NoError(t, err)
	require.NotEmpty(t, res.Matches)
	for _, m := range res.Matches {
		d, ok := document.NewFileRef(m.Path).Date()
		require.True(t, ok, "%s", m.Path)
		require.Equal(t, "2026", d[:4], "%s: the name decides for a document that has one", m.Path)
	}
	require.Len(t, res.Matches, 10)

	// And the undated document is reachable only through the record: a range over the
	// year it LANDED in finds it, and no name in the corpus mentions that year.
	byRecord, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 50,
		"2027-01-01", "2027-12-31")
	require.NoError(t, err)
	require.Len(t, byRecord.Matches, 1)
	require.Equal(t, undatedLandedDoc, byRecord.Matches[0].Path)
}

// TestAnInvalidRangeIsRefused: a mistyped date is REFUSED and not ignored. A caller that
// got the whole corpus back would be reading an answer to a different question.
func TestAnInvalidRangeIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnInvalidRangeIsRefused")()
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
	defer testspan.Open(t, testspan.Assert, "TestACutAnswerSaysItWasCut")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const many = search.PhraseSeats + 25
	for i := 0; i < many; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("2026-08-%02d-doc%04d.md", i%28+1, i),
			"the beacon is mentioned here and nothing else is", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	cut, err := s.SearchFiles("ns", "proj", "beacon", "content", "", "")
	require.NoError(t, err)
	require.Len(t, cut.Matches, search.PhraseSeats)
	require.True(t, cut.Truncated, "exact mode: the walk had more than the answer holds")

	hy, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.True(t, hy.Truncated, "hybrid: the same walk, the same ceiling, the same fact")

	// And an answer that ENDED says nothing, which is what makes the mark worth
	// reading. One day of the twenty-eight the names spread over is a small enough
	// slice to fit.
	whole, err := s.SearchFiles("ns", "proj", "beacon", "content", "2026-08-01", "2026-08-01")
	require.NoError(t, err)
	require.NotEmpty(t, whole.Matches)
	require.Less(t, len(whole.Matches), search.PhraseSeats)
	require.False(t, whole.Truncated, "a narrowed search that fits is not cut")

	hyNarrow, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10,
		"2026-08-01", "2026-08-01")
	require.NoError(t, err)
	require.False(t, hyNarrow.Truncated, "and narrowing is the move the mark exists to prompt")
}

func mustWithin(t *testing.T, from, to string) search.Within {
	t.Helper()
	w, err := search.ParseWithin(from, to)
	require.NoError(t, err)
	return w
}
