package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// rangeFixture writes documents across three years, plus one whose name carries no date
// at all, all containing the same term.
func rangeFixture(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(path, text string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, text, nil)
		require.NoError(t, err)
	}
	for _, year := range []string{"2024", "2025", "2026"} {
		for i := 1; i <= 10; i++ {
			write(fmt.Sprintf("%s-06-%02d-note%02d.md", year, i, i),
				"the beacon is mentioned here and nothing else is")
		}
	}
	write("undated-note.md", "the beacon is mentioned here and nothing else is")
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")
	return s
}

// TestTheRangeBoundsThePostingsWalk is the central claim of the date range, as a measurement: a document
// outside the range is not traversed, not decoded and not scored.
//
// The count is the whole point. A range that FILTERED would decode all thirty-one
// postings and hand back ten; this one decodes ten.
func TestTheRangeBoundsThePostingsWalk(t *testing.T) {
	s := rangeFixture(t)
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)
	require.IsType(t, &indexTerms{}, src, "this test must measure the postings, not the fallback walk")
	require.Equal(t, 31, src.df("beacon"), "thirty dated documents and one dateless one")

	whole := &countingSource{inner: src}
	for range termStream(whole, qterms, search.Within{}) {
	}
	require.Equal(t, 31, whole.pulled, "unnarrowed: every posting of the term")

	within, err := search.ParseWithin("2025-01-01", "2025-12-31")
	require.NoError(t, err)
	narrowed := &countingSource{inner: src}
	var got []string
	for h := range termStream(narrowed, qterms, within) {
		got = append(got, h.Path)
	}
	require.Len(t, got, 10, "the ten documents of 2025")
	require.Equal(t, 10, narrowed.pulled,
		"and only their postings were decoded: the range is a key range, not a filter")
	for _, p := range got {
		d, ok := document.NewFileRef(p).Date()
		require.True(t, ok)
		require.True(t, d >= "2025-01-01" && d <= "2025-12-31", p)
	}
}

// TestADatelessDocumentIsOutsideEveryRange pins the decision that a document with no date is outside every range.
//
// A range asks for the documents of a period. A document that names no period is not
// known to be in one, so it is not in it — in the postings walk, in the substring walk,
// and in the statement Within.Holds makes. Unnarrowed, it is retrieved as it always was.
func TestADatelessDocumentIsOutsideEveryRange(t *testing.T) {
	s := rangeFixture(t)
	const dateless = "undated-note.md"
	qterms := lexicalTokens("beacon")
	src := s.termSourceFor("ns", "proj", qterms)
	require.NotNil(t, src)

	unnarrowed := map[string]bool{}
	for h := range termStream(src, qterms, search.Within{}) {
		unnarrowed[h.Path] = true
	}
	require.True(t, unnarrowed[dateless], "unnarrowed, a dateless document is ordinary")

	// Every range, including the widest one a caller can name and one with only an
	// open lower end.
	for _, w := range []struct{ from, to string }{
		{"2024-01-01", "2026-12-31"},
		{"", "2026-12-31"},
		{"1900-01-01", ""},
		{"", ""},
	} {
		within, err := search.ParseWithin(w.from, w.to)
		require.NoError(t, err)
		seen := map[string]bool{}
		for h := range termStream(src, qterms, within) {
			seen[h.Path] = true
		}
		if !within.Set() {
			require.True(t, seen[dateless], "the unset range is the whole corpus")
			continue
		}
		require.False(t, seen[dateless], "from=%q to=%q: a dateless document is in no range", w.from, w.to)
	}

	// The substring walk says the same thing, and it is the same statement rather than
	// a second one.
	q, qerr := document.NewQuery("beacon", nil)
	require.NoError(t, qerr)
	within, err := search.ParseWithin("2024-01-01", "2026-12-31")
	require.NoError(t, err)
	res, err := s.SearchFiles("ns", "proj", q, "content", within)
	require.NoError(t, err)
	for _, m := range res.Matches {
		require.NotEqual(t, dateless, m.Path)
	}
	require.Len(t, res.Matches, 30)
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
		require.True(t, ok, "%s: a dateless document is outside the range", m.Path)
		require.True(t, d >= "2026-01-01" && d <= "2026-12-31", m.Path)
	}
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

		q, qerr := document.NewQuery("beacon", nil)
		require.NoError(t, qerr)
		_, werr := search.ParseWithin(c.from, c.to)
		require.ErrorIs(t, werr, search.ErrDateRange)
		_ = q
	}
}

// TestACutAnswerSaysItWasCut: an answer that STOPPED must not look like one that
// ENDED. It is the whole difference between "these are the matches" and "these are two
// hundred of the matches".
func TestACutAnswerSaysItWasCut(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for i := 0; i < search.PhraseSeats+25; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("2026-08-%02d-doc%04d.md", i%28+1, i),
			"the beacon is mentioned here and nothing else is", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(120*time.Second), "WAL drain")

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
	whole, err := s.SearchFiles("ns", "proj", q, "content", mustWithin(t, "2026-08-01", "2026-08-03"))
	require.NoError(t, err)
	require.Less(t, len(whole.Matches), search.PhraseSeats)
	require.False(t, whole.Truncated, "a narrowed search that fits is not cut")

	hyNarrow, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10,
		"2026-08-01", "2026-08-03")
	require.NoError(t, err)
	require.False(t, hyNarrow.Truncated, "and narrowing is the move the mark exists to prompt")
}

func mustWithin(t *testing.T, from, to string) search.Within {
	t.Helper()
	w, err := search.ParseWithin(from, to)
	require.NoError(t, err)
	return w
}
