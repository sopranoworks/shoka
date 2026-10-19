package search

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The recency place, where the rule lives (2026-08-22 §2b).
//
// These are pkg/librarian's recency_test.go (TestRecencySlotSwap), slot_eviction_test.go
// and slot_relevance_test.go, moved with the rule they are about. What they assert is
// unchanged in substance; what changed is that they assert it of the DECISION, over an
// answer, rather than of a consumer's list of hits — and that two facts the consumer never
// had are now in the test's reach: what the judge promoted, and the corpus's own order.
//
// One property was deliberately dropped and it is asserted as dropped below: a row no
// longer has to carry a DATE to win the place. See SlotEligible.

// readingOf builds an answer over the given documents and returns what the answer says to
// read, as paths, together with the rows.
//
// The documents' names carry their dates, which is what testCorpus.Compare reads — the
// stand-in for the corpus's own rule. A nil similarity is a document nothing measured.
func readingOf(t *testing.T, places int, served []string, docs []slotDoc) ([]string, []Match) {
	t.Helper()
	corpus := &testCorpus{name: "reading", byMeaning: map[string]Retrieved{}}
	q := askOf(t, corpus, "a question", 0).Reading(places, served)
	c := q.candidates(PhraseSeats, theAnswer)
	for _, d := range docs {
		ch := namedChunk(t, d.path, 0, "text")
		require.NoError(t, c.admit(ch, 1))
		if d.sim != nil {
			corpus.byMeaning[d.path] = Retrieved{At: ch, Score: *d.sim}
		}
	}
	res := c.MakeResult()
	out := make([]string, 0, len(res.Reading))
	for _, i := range res.Reading {
		out = append(out, res.Matches[i].Path)
	}
	return out, res.Matches
}

type slotDoc struct {
	path string
	sim  *float64
}

func dated(date string) slotDoc { return slotDoc{path: "reports/" + date + "-doc.md"} }

func datedAt(date string, sim float64) slotDoc {
	s := sim
	return slotDoc{path: "reports/" + date + "-doc.md", sim: &s}
}

func named(path string) slotDoc { return slotDoc{path: path} }

// TestTheRecencyPlaceFiresOnlyOnAStrictlyNewerOutsider is §2.3's bound rule: fire only
// when a row outside the read places is STRICTLY newer than every row within them.
//
// No document here carries a similarity, which is exactly the condition under which the
// relevance constraint stands aside — so these assert what they always asserted.
func TestTheRecencyPlaceFiresOnlyOnAStrictlyNewerOutsider(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecencyPlaceFiresOnlyOnAStrictlyNewerOutsider")()
	newest := "reports/2026-12-31-doc.md"

	t.Run("fires when strictly newer outside the places", func(t *testing.T) {
		read, _ := readingOf(t, 3, nil, []slotDoc{
			dated("2026-01-01"), dated("2026-01-02"), dated("2026-01-03"), named(newest)})
		// The place spent is the OLDEST evictable one — index 1, dated 2026-01-02 —
		// and never index 0, and never the newest inside (index 2).
		require.Equal(t, []string{
			"reports/2026-01-01-doc.md", newest, "reports/2026-01-03-doc.md"}, read)
	})

	t.Run("no fire when the newest is already inside", func(t *testing.T) {
		read, _ := readingOf(t, 3, nil, []slotDoc{
			named(newest), dated("2026-01-02"), dated("2026-01-03"), dated("2026-06-01")})
		require.Equal(t, []string{
			newest, "reports/2026-01-02-doc.md", "reports/2026-01-03-doc.md"}, read)
	})

	t.Run("no fire on equal dates", func(t *testing.T) {
		// Four distinct documents that the corpus's rule cannot separate — one day,
		// nothing else to go on — which is the true tie the bound is about.
		read, _ := readingOf(t, 3, nil, []slotDoc{
			named("reports/2026-05-01-a.md"), named("reports/2026-05-01-b.md"),
			named("reports/2026-05-01-c.md"), named("reports/2026-05-01-d.md")})
		require.Equal(t, []string{"reports/2026-05-01-a.md",
			"reports/2026-05-01-b.md", "reports/2026-05-01-c.md"}, read)
	})

	t.Run("no fire when nothing is outside", func(t *testing.T) {
		read, _ := readingOf(t, 3, nil, []slotDoc{dated("2026-01-01"), dated("2026-12-31")})
		require.Equal(t, []string{"reports/2026-01-01-doc.md", "reports/2026-12-31-doc.md"}, read)
	})

	t.Run("an already-read outsider cannot win the place", func(t *testing.T) {
		read, _ := readingOf(t, 3, []string{newest}, []slotDoc{
			dated("2026-01-01"), dated("2026-01-02"), dated("2026-01-03"), named(newest)})
		require.Equal(t, []string{"reports/2026-01-01-doc.md",
			"reports/2026-01-02-doc.md", "reports/2026-01-03-doc.md"}, read,
			"promoting it would spend the place on a marker saying it was already shown")
	})
}

// TestTheRecencyPlaceIsNotSpentOnASeatTheJudgeWon is the `protected` rule, restored. It is
// the one thing pkg/librarian's version could not do after the judge moved inside the
// derivation, because "the cross-encoder moved me" is not a fact a row carries.
//
// BREAK AND RESTORE (2026-08-22 §2b): drop the promoted check from C.reading and the
// judge's seat is spent:
//
//	--- FAIL: TestTheRecencyPlaceIsNotSpentOnASeatTheJudgeWon
//	    Error: Not equal: expected: []string{"…2026-01-01…","…2026-01-02…","…2026-01-03…"}
//	                      actual  : []string{"…2026-01-01…","…2026-12-31…","…2026-01-03…"}
func TestTheRecencyPlaceIsNotSpentOnASeatTheJudgeWon(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecencyPlaceIsNotSpentOnASeatTheJudgeWon")()
	newest := "reports/2026-12-31-doc.md"
	corpus := &testCorpus{name: "reading-judge", byMeaning: map[string]Retrieved{}}
	q := askOf(t, corpus, "a question", 0).Reading(3, nil)
	c := q.candidates(PhraseSeats, theAnswer)
	for _, p := range []string{"reports/2026-01-01-doc.md", "reports/2026-01-02-doc.md",
		"reports/2026-01-03-doc.md", newest} {
		require.NoError(t, c.admit(namedChunk(t, p, 0, "text"), 1))
	}

	// Without the judge, the place goes to the oldest evictable row: index 1.
	plain := c.MakeResult()
	require.Equal(t, []int{0, 3, 2}, plain.Reading)

	// The judge seated exactly that row. It is not the place's to spend, and the rule
	// DECLINES rather than choosing a different victim.
	c.promoted = map[string]bool{"reports/2026-01-02-doc.md": true}
	judged := c.MakeResult()
	require.Equal(t, []int{0, 1, 2}, judged.Reading)
	got := make([]string, 0, 3)
	for _, i := range judged.Reading {
		got = append(got, judged.Matches[i].Path)
	}
	require.Equal(t, []string{"reports/2026-01-01-doc.md",
		"reports/2026-01-02-doc.md", "reports/2026-01-03-doc.md"}, got)
}

// TestSlotEvicteeIsOnlyAboutRecency pins the choice of which place is spent: the
// temporally oldest, never the first, ties advancing.
func TestSlotEvicteeIsOnlyAboutRecency(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotEvicteeIsOnlyAboutRecency")()
	later := func(days []int) func(a, b int) bool {
		return func(a, b int) bool { return days[a] > days[b] }
	}
	require.Equal(t, 1, SlotEvictee(3, later([]int{3, 1, 2})),
		"the oldest of the evictable places")
	require.Equal(t, 2, SlotEvictee(3, later([]int{1, 3, 2})),
		"still the oldest, and never index 0 even when index 0 is the oldest of all")
	require.Equal(t, 0, SlotEvictee(1, later([]int{5})),
		"one place and nothing evictable: the rule degrades to the last place")
	require.Equal(t, 2, SlotEvictee(3, later([]int{1, 1, 1})),
		"no temporal information at all: the lowest-ranked place, which is what this was")
}

// TestSlotEligibilityIsRelativeToTheAnswersBest pins the relevance band: measured against
// the best cosine IN THIS ANSWER, absent measurement standing aside entirely, and an
// unscored row inside a scored answer refused.
func TestSlotEligibilityIsRelativeToTheAnswersBest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotEligibilityIsRelativeToTheAnswersBest")()
	row := func(sim float64) Match { return Match{Path: "p", Similarity: &sim} }
	bare := Match{Path: "p"}

	scored := []Match{row(0.80), row(0.75), row(0.64)}
	top, measured := SlotSimilarityTop(scored)
	require.True(t, measured)
	require.InDelta(t, 0.80, top, 1e-12)
	require.True(t, SlotEligible(row(0.75), top, measured))
	require.True(t, SlotEligible(row(0.70), top, measured),
		"exactly one band below the best is INSIDE the band; the gap is compared, not a floor")
	require.False(t, SlotEligible(row(0.64), top, measured))
	require.False(t, SlotEligible(bare, top, measured),
		"a document with no stored vector yet cannot be shown to be competitive")

	// The same absolute cosine, in an answer whose best is lower, is eligible: the band
	// is relative because cosines are not comparable across queries.
	lower := []Match{row(0.70), row(0.64)}
	top, measured = SlotSimilarityTop(lower)
	require.True(t, SlotEligible(row(0.64), top, measured))

	// An answer that measured nothing: every row eligible, exactly as before the band
	// existed. This is every embedder-less deployment.
	top, measured = SlotSimilarityTop([]Match{bare, bare})
	require.False(t, measured)
	require.True(t, SlotEligible(bare, top, measured))
}

// TestARowWithNoDateCanStillWinTheRecencyPlace is the property that was DROPPED, asserted
// as dropped so it cannot be reintroduced by accident.
//
// pkg/librarian's SlotEligible refused a hit whose name carried no date and whose record
// could not place it, because it had no order for one. Inside the path every document has
// a position: the corpus's rule puts one the record cannot date at the unlanded position,
// which is the newest there is and is the honest answer for a document written moments
// ago. So the filter has no counterpart here, exactly as it has none in C.keptAdditions.
func TestARowWithNoDateCanStillWinTheRecencyPlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARowWithNoDateCanStillWinTheRecencyPlace")()
	corpus := &testCorpus{name: "undated", byMeaning: map[string]Retrieved{}}
	// The fixture's rule, stated: an undated document is newer than every dated one,
	// which is what the corpus answers for a document the record cannot place.
	corpus.compare = map[string]int{
		"docs/undated.md|reports/2026-01-01-doc.md": -1,
		"docs/undated.md|reports/2026-01-02-doc.md": -1,
		"docs/undated.md|reports/2026-01-03-doc.md": -1,
	}
	q := askOf(t, corpus, "a question", 0).Reading(3, nil)
	c := q.candidates(PhraseSeats, theAnswer)
	for _, p := range []string{"reports/2026-01-01-doc.md", "reports/2026-01-02-doc.md",
		"reports/2026-01-03-doc.md", "docs/undated.md"} {
		require.NoError(t, c.admit(namedChunk(t, p, 0, "text"), 1))
	}
	res := c.MakeResult()
	require.Equal(t, []int{0, 3, 2}, res.Reading,
		"the corpus places it, so the place is its to win")
}

// TestAnAnswerSaysNothingAboutReadingWhenTheCallerReadsNothing is the search_files case,
// which is every consumer but one: a question that named no read places gets an answer
// that names none.
func TestAnAnswerSaysNothingAboutReadingWhenTheCallerReadsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnAnswerSaysNothingAboutReadingWhenTheCallerReadsNothing")()
	read, rows := readingOf(t, 0, nil, []slotDoc{
		dated("2026-01-01"), dated("2026-01-02"), dated("2026-12-31")})
	require.Empty(t, read)
	require.Len(t, rows, 3, "and the rows are untouched")
}

// TestTheRelevanceDistantNewestDoesNotWinThePlace is the 2026-08-06 reproduction, at R: a
// newer document that is not about the question does not take the place a corrective needs.
func TestTheRelevanceDistantNewestDoesNotWinThePlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRelevanceDistantNewestDoesNotWinThePlace")()
	read, _ := readingOf(t, 3, nil, []slotDoc{
		datedAt("2026-07-20", 0.646),
		datedAt("2026-07-21", 0.640),
		datedAt("2026-07-19", 0.638),
		// Newer than everything inside, and 0.219 below the best: the shape of the
		// document that actually took the place before the band existed.
		datedAt("2026-07-24", 0.427),
	})
	require.Equal(t, []string{"reports/2026-07-20-doc.md",
		"reports/2026-07-21-doc.md", "reports/2026-07-19-doc.md"}, read)

	// The same shape with the outsider inside the band: it wins, and it takes the
	// temporally oldest place (index 2), not the newest inside (index 1).
	read, _ = readingOf(t, 3, nil, []slotDoc{
		datedAt("2026-07-20", 0.646),
		datedAt("2026-07-21", 0.640),
		datedAt("2026-07-19", 0.638),
		datedAt("2026-07-24", 0.600),
	})
	require.Equal(t, []string{"reports/2026-07-20-doc.md",
		"reports/2026-07-21-doc.md", "reports/2026-07-24-doc.md"}, read)
}
