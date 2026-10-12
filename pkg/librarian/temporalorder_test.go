package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The result set's temporal order, stated (2026-08-08).
//
// On the measured failure every document in the answer carried `[dated 2026-07-22]`. The
// date was present, on every one of them, and identical — so it could not say which came
// after which. These pin what the annotation now states, and just as importantly what it
// refuses to state.

func TestTemporalRanks_OrdersNewestFirstAndTiesShareARank(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalRanks_OrdersNewestFirstAndTiesShareARank")()
	// The measured shape: one day, distinct commit times, plus an older day and an
	// undated document.
	hits := []Hit{
		{Path: "reports/2026-07-22-verify.md", Modified: clock(1, 49)},
		{Path: "reports/2026-07-22-convert.md", Modified: clock(2, 58)},
		{Path: "docs/no-date.md"},
		{Path: "reports/2026-07-21-earlier.md", Modified: clock(1, 45)},
		{Path: "reports/2026-07-22-investigate.md", Modified: clock(2, 0)},
	}
	ranks, dated := TemporalRanks(hits)
	assert.Equal(t, 4, dated, "the undated document has no position and is not counted")
	assert.Equal(t, []int{3, 1, 0, 4, 2}, ranks,
		"newest first by day, then by commit time; undated is 0")

	// The relation the reader needed: the corrective is later than all three it corrects.
	assert.Less(t, ranks[1], ranks[0])
	assert.Less(t, ranks[1], ranks[3])
	assert.Less(t, ranks[1], ranks[4])
}

// A tie is two documents the corpus does not order. Giving them adjacent ranks would
// assert an ordering no fact supports, so they share one — and the rank after a tie
// skips, the way a competition ranking does, so the numbers still count documents.
func TestTemporalRanks_TiesShareARank(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalRanks_TiesShareARank")()
	hits := []Hit{
		{Path: "a/2026-07-22-one.md"}, // same day, no commit time: unordered
		{Path: "b/2026-07-22-two.md"},
		{Path: "c/2026-07-20-old.md"},
	}
	ranks, dated := TemporalRanks(hits)
	assert.Equal(t, 3, dated)
	assert.Equal(t, []int{1, 1, 3}, ranks, "the two same-day undordered documents share rank 1")
}

// The day still dominates the commit time here, exactly as HitLater has it: a
// freshly-ingested old document does not become the newest.
func TestTemporalRanks_DayDominatesCommitTime(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalRanks_DayDominatesCommitTime")()
	hits := []Hit{
		{Path: "reports/2026-07-01-old.md", Modified: time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)},
		{Path: "reports/2026-07-19-new.md"},
	}
	ranks, _ := TemporalRanks(hits)
	assert.Equal(t, []int{2, 1}, ranks)
}

func TestTemporalRanks_NoDatedHits(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalRanks_NoDatedHits")()
	ranks, dated := TemporalRanks([]Hit{{Path: "a.md"}, {Path: "b.md"}})
	assert.Equal(t, 0, dated)
	assert.Equal(t, []int{0, 0}, ranks)
	assert.Empty(t, temporalOrderLabel(0, 0))
}

func TestTemporalOrderLabel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalOrderLabel")()
	assert.Equal(t, "newest of 10", temporalOrderLabel(1, 10))
	assert.Equal(t, "2nd newest of 10", temporalOrderLabel(2, 10))
	assert.Equal(t, "3rd newest of 10", temporalOrderLabel(3, 10))
	assert.Equal(t, "4th newest of 10", temporalOrderLabel(4, 10))
	assert.Equal(t, "11th newest of 30", temporalOrderLabel(11, 30))
	assert.Equal(t, "21st newest of 30", temporalOrderLabel(21, 30))
	// A position is a statement about documents relative to EACH OTHER. With one
	// dated document there is no relation, and "newest of 1" would read as though
	// there were.
	assert.Empty(t, temporalOrderLabel(1, 1), "a single dated result has no position to state")
}

func TestDateStatusMeta(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDateStatusMeta")()
	assert.Equal(t, " [dated 2026-07-22, 3rd newest of 10, status: active]",
		dateStatusMeta("2026-07-22", "3rd newest of 10", "active"))
	assert.Equal(t, " [dated 2026-07-22, status: active]", dateStatusMeta("2026-07-22", "", "active"))
	assert.Equal(t, " [dated 2026-07-22]", dateStatusMeta("2026-07-22", "", ""))
	assert.Equal(t, " [dated 2026-07-22, newest of 4]", dateStatusMeta("2026-07-22", "newest of 4", ""))
	assert.Equal(t, " [status: active]", dateStatusMeta("", "", "active"))
	assert.Empty(t, dateStatusMeta("", "", ""))
	// A position with no date is not rendered: DateLabel is what produces a rank, so
	// the two are set together, and a bare position beside no date is unreadable.
	assert.Equal(t, " [status: active]", dateStatusMeta("", "9th newest of 10", "active"))
}

// orderedCorpus serves a fixed hit list over a real filesystem root.
type orderedCorpus struct {
	inner Corpus
	hits  []Hit
}

func (c *orderedCorpus) Search(context.Context, string, int) ([]Hit, error) { return c.hits, nil }
func (c *orderedCorpus) List(ctx context.Context, path string) ([]Entry, error) {
	return c.inner.List(ctx, path)
}
func (c *orderedCorpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	return c.inner.Read(ctx, path, offset, limit)
}

// TestSearchRendering_StatesTheOrderOfSameDayDocuments is the measured case in miniature.
//
// Five documents, all `2026-07-22`: four of the superseded line and the corrective. The
// date annotation is identical on every one of them, which is why the run that produced
// this directive answered from the majority and said, in as many words, "No later
// document supersedes this". The corpus knows the order — the commit times differ, and
// HitLater has used them as the same-day tie-break since 2026-07-25 — and it is now
// stated to the reader.
func TestSearchRendering_StatesTheOrderOfSameDayDocuments(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchRendering_StatesTheOrderOfSameDayDocuments")()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "reports"), 0o755))
	// Every one of them carries the SAME filename date — the condition that made the
	// existing annotation useless — and differs only in commit time.
	day := func(h, m int) time.Time { return time.Date(2026, 7, 22, h, m, 0, 0, time.UTC) }
	// Retrieval order is the ranked order, which on the real corpus put the corrective
	// 8th of 10 while superseded documents took the auto-read slots.
	docs := []struct {
		slug, body string
		commit     time.Time
	}{
		{"verify", "CreateRepo calls PlainInit(projPath, false).", day(1, 49)},
		{"investigate", "Non-bare is not architecturally necessary.", day(2, 0)},
		{"merge", "Merge the two sibling branches.", day(16, 1)},
		{"convert", "CreateRepo now calls PlainInit(projPath, true): bare.", day(2, 58)},
		{"scaffold", "Adopt the shared scaffold package.", day(15, 50)},
	}
	var hits []Hit
	for _, d := range docs {
		path := "reports/2026-07-22-" + d.slug + ".md"
		require.NoError(t, os.WriteFile(filepath.Join(root, path),
			[]byte("---\nstatus: active\n---\n"+d.body+"\n"), 0o644))
		hits = append(hits, Hit{Path: path, Modified: d.commit, Snippet: d.body})
	}

	c := &orderedCorpus{inner: NewFSCorpus(root), hits: hits}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"bare"}`))
	require.False(t, res.isError)

	// Positions, by the commit times above: merge 1st, scaffold 2nd, convert 3rd,
	// investigate 4th, verify 5th.
	for path, want := range map[string]string{
		"merge":       "newest of 5",
		"scaffold":    "2nd newest of 5",
		"convert":     "3rd newest of 5",
		"investigate": "4th newest of 5",
		"verify":      "5th newest of 5",
	} {
		assert.Contains(t, res.content, fmt.Sprintf("reports/2026-07-22-%s.md", path))
		assert.Contains(t, res.content, want, "the position of %s must be stated", path)
	}

	// The relation the reader needed, and could not previously get: the corrective is
	// stated to be later than all three documents of the superseded line.
	assert.Contains(t, res.content, "3rd newest of 5", "the corrective")
	assert.Contains(t, res.content, "4th newest of 5", "the investigation it corrects")
	assert.Contains(t, res.content, "5th newest of 5", "the verification it corrects")

	// It is a position, not a verdict. Nothing in the rendering claims a supersession.
	assert.NotContains(t, res.content, "supersede")
	assert.NotContains(t, res.content, "current state")
	assert.NotContains(t, res.content, "obsolete")
}

// The annotation reaches the "Other results" lines too — the half of the result set the
// model is told to read but is not handed. On the measured failure the corrective spent
// one of its two searches there.
func TestSearchRendering_OtherResultsCarryThePosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchRendering_OtherResultsCarryThePosition")()
	root := t.TempDir()
	var hits []Hit
	for i := 1; i <= 6; i++ {
		name := fmt.Sprintf("reports/2026-07-2%d-doc.md", i)
		require.NoError(t, os.MkdirAll(filepath.Join(root, "reports"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("body\n"), 0o644))
		hits = append(hits, Hit{Path: name, Snippet: "body"})
	}
	c := &orderedCorpus{inner: NewFSCorpus(root), hits: hits}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"body"}`))
	require.False(t, res.isError)
	require.Contains(t, res.content, "Other results:")
	// Each line carries the date AND the position, side by side. That is the subject
	// here: the half of the set the model is told to read but is not handed.
	assert.Contains(t, res.content, "(dated 2026-07-26, newest of 6, offset 0)")
	assert.Contains(t, res.content, "(dated 2026-07-25, 2nd newest of 6, offset 0)")
	assert.Contains(t, res.content, "(dated 2026-07-24, 3rd newest of 6, offset 0)")
	// And the auto-read sections carry it too, in the same words.
	assert.Contains(t, res.content, "reports/2026-07-23-doc.md [dated 2026-07-23, 4th newest of 6]")

	// This corpus says nothing about which rows to read (librarian.ReadingCorpus), so
	// the top three are read and no recency place is spent. That is the whole behaviour
	// for a corpus with no ranking to speak from: the rule that spends such a place needs
	// what the judge promoted and what the meaning retrieval measured, neither of which a
	// Hit carries, so it lives in the derivation now (2026-08-22 §2b) and an answer that
	// does not come from one is read from the top.
	_, says := interface{}(c).(ReadingCorpus)
	assert.False(t, says, "the fixture is deliberately not a ReadingCorpus")
}

// ProjectDocuments: this stand-in's project holds no documents.
func (c *orderedCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }
