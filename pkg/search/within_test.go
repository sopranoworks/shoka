package search

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestANarrowedSearchIsADifferentField pins the identity
// claim: a narrowed search is a different field.
//
// A date range says which part of the corpus is being looked at, which is what CTX is —
// so two questions narrowed differently are two fields, and their candidates never meet.
// It is the same mechanism that keeps two corpora's candidates apart, applied to the
// member that was added to the field.
func TestANarrowedSearchIsADifferentField(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANarrowedSearchIsADifferentField")()
	corpus := &testCorpus{name: "one"}
	corpus.terms = []Retrieved{atNoVector("a.md", 3), atNoVector("b.md", 2)}

	whole, err := askOf(t, corpus, "a question", 0).ToClex()
	require.NoError(t, err)
	narrow, err := askWithin(t, corpus, "a question", "2026-01-01", "2026-12-31").ToClex()
	require.NoError(t, err)
	otherNarrow, err := askWithin(t, corpus, "a question", "2025-01-01", "2025-12-31").ToClex()
	require.NoError(t, err)

	_, err = whole.Then(narrow)
	require.ErrorIs(t, err, ErrDifferentField, "narrowed and unnarrowed are two fields")
	_, err = narrow.Then(otherNarrow)
	require.ErrorIs(t, err, ErrDifferentField, "two different ranges are two fields")

	// The same range is the same field, whichever call produced it.
	again, err := askWithin(t, corpus, "a question", "2026-01-01", "2026-12-31").ToClex()
	require.NoError(t, err)
	_, err = narrow.Then(again)
	require.NoError(t, err, "the same range is the same field")
}

// TestAnOpenEndIsFilledAtTheDoor: an absent end is not a sentinel downstream. It becomes
// the corresponding end of what the ordering can express, so every consumer compares two
// bounds and none branches on absence.
func TestAnOpenEndIsFilledAtTheDoor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnOpenEndIsFilledAtTheDoor")()
	w, err := ParseWithin("", "2026-08-19")
	require.NoError(t, err)
	require.True(t, w.Set())
	require.Equal(t, recency.EarliestLabel, w.From())
	require.Equal(t, "2026-08-19", w.To())

	w, err = ParseWithin("2026-08-19", "")
	require.NoError(t, err)
	require.Equal(t, recency.LatestLabel, w.To())

	// Two empty strings are the whole corpus, and that is not an error.
	w, err = ParseWithin("", "")
	require.NoError(t, err)
	require.False(t, w.Set())
	require.Equal(t, "", w.String())
}

// TestARangeRefusesWhatItCannotMean: a mistyped date is refused rather than ignored.
func TestARangeRefusesWhatItCannotMean(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARangeRefusesWhatItCannotMean")()
	for _, c := range []struct{ from, to string }{
		{"2026-13-01", ""},
		{"2026-08-32", ""},
		{"", "20260819"},
		{"0000-12-31", ""},
		{"2026-08-19", "2026-08-18"},
	} {
		_, err := ParseWithin(c.from, c.to)
		require.ErrorIs(t, err, ErrDateRange, "from=%q to=%q", c.from, c.to)
	}
}

// TestTheDoorRefusesWhatTheOrderingCouldNotPlace: the label check at the door is the
// module's, not a second statement of it, so a range end that recency could not turn into
// a bound never reaches a stage that would have to guess.
func TestTheDoorRefusesWhatTheOrderingCouldNotPlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDoorRefusesWhatTheOrderingCouldNotPlace")()
	require.True(t, recency.ValidLabel(recency.EarliestLabel))
	require.True(t, recency.ValidLabel(recency.LatestLabel))
	for _, bad := range []string{"0000-01-01", "2026-13-01", "2026-08-32", "20260819"} {
		require.False(t, recency.ValidLabel(bad), bad)
		_, err := ParseWithin(bad, "")
		require.ErrorIs(t, err, ErrDateRange, bad)
	}
}
