package librariansrc_test

// The acceptance case every existing temporal gate lacks (2026-08-06).
//
// `temporal-scale` and `temporal-same-day` build corpora in which every document shares
// one filename date. In such a corpus the corrective is ALWAYS the globally newest
// document, so the single recency slot cannot be stolen and both gates pass at every
// commit — including the ones where the real corpus was broken. That is why they proved
// nothing: the failure needs a corpus that KEPT WORKING after the correction was written.
//
// This case supplies that: a same-day stale/corrective pair, and documents dated two days
// LATER which are topically adjacent enough to be retrieved but semantically distant from
// the question. That is the shape of the 2026-08-06 reproduction pair, and of the reported
// gitcote pair before it.
//
// It is hermetic and deterministic. Retrieval runs for real — real BM25, real ranking, real
// git commit times — and only the embedder is a stub, so cosines are fixed and the case
// neither needs a model nor varies between runs.

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// fixedEmbedder returns a vector chosen by which marker the text contains, so the cosine
// between the query and each document is a property of the CASE rather than of a model.
// Anything unrecognised lands far from the query.
type fixedEmbedder struct{}

func (fixedEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	// Three orthogonal-ish directions; the mix decides the cosine.
	var v []float64
	switch {
	case strings.Contains(text, "ZQUERY"):
		v = []float64{1, 0, 0}
	case strings.Contains(text, "ZNEAR"): // on-topic documents: cosine ~0.98 to the query
		v = []float64{0.98, 0.199, 0}
	case strings.Contains(text, "ZMID"): // the corrective: still competitive, ~0.93
		v = []float64{0.93, 0.367, 0}
	default: // topically adjacent but semantically distant: ~0.55
		v = []float64{0.55, 0.835, 0}
	}
	return vector.New(v)
}

// slotAcceptanceCorpus writes the corpus and returns the store plus the corrective's path.
//
// Commit ordering is load-bearing and asserted, not assumed: the corrective must be
// committed strictly after the stale document, and git commit time is second-resolution,
// so the write is spaced deliberately.
func slotAcceptanceCorpus(t *testing.T) (*storage.FSGitStorage, string, string) {
	t.Helper()
	const ns, proj = "acc", "temporal"
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	var commitSec atomic.Int64
	commitSec.Store(time.Now().Unix())
	s.SetCommitClock(func() time.Time { return time.Unix(commitSec.Load(), 0) })
	require.NoError(t, s.CreateProject(ns, proj))

	write := func(path, body string) {
		_, werr := s.WriteFileVersioned(ns, proj, path, body, "")
		require.NoError(t, werr)
	}

	const stale = "reports/2026-07-22-investigate-minting-complete.md"
	const corrective = "reports/2026-07-22-unify-minting-complete.md"

	// Older on-topic background, dense in the query's terms. These fill the top relevance
	// slots and are all dated BEFORE the pair, which is what leaves the bar clearable —
	// the shape the real reproduction had, where every top-3 hit shared the pair's day.
	for i := 0; i < 2; i++ {
		write(fmt.Sprintf("reports/2026-07-21-minting-background-%d.md", i),
			"# Minting background ZNEAR\n\n"+
				strings.Repeat("Minting ids collisions minter format suffix granular.\n", 14))
	}

	// The superseded state: long, detailed, term-dense — the shape a real investigation
	// report has, and the reason BM25 favours it.
	write(stale, "# Investigate minting ZNEAR\n\n"+
		"The order id minting paths are independent. Each mints its own id and neither "+
		"checks the other. The minting format is second-granular with no suffix and the "+
		"minter performs no collision handling of any kind.\n"+
		strings.Repeat("Minting ids collisions format minter independent paths.\n", 12))

	// The correction, committed LATER on the SAME filename date, with its reversal under
	// a headline about something else — the property that keeps it out of the top slots.
	//
	// The ordering is made by the store's commit clock, not by sleeping past a second. Git
	// commit times are second-resolution, so two writes inside one second share a commit
	// second and the later-commit tie-break this Case is built on does not exist; the old
	// form slept 1.2s between the writes, but a commit is stamped when it LANDS, after the
	// write is acknowledged, so a commit that landed late put both in one second anyway
	// (shown with the stale commit held for 1.3s: same second, four runs of four). Now the
	// clock says one second for everything written so far, the WAL is drained so that
	// "so far" has landed, and the clock moves two seconds before the correction is written.
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
	commitSec.Add(2)
	write(corrective, "# Unify minting ZMID\n\n"+
		"Both minting paths now call one shared minter. The minting format gained a "+
		"collision-avoiding suffix and the earlier independent-paths description no "+
		"longer holds. Minting ids collisions.\n")

	// Documents dated TWO DAYS LATER. They touch the topic once — so retrieval pulls them
	// in — but they are about something else and rank below the pair. This is exactly the
	// population that was taking the slot, and it is what no existing gate has.
	for i := 0; i < 6; i++ {
		write(fmt.Sprintf("reports/2026-07-24-adopt-event-struct-%d-complete.md", i),
			fmt.Sprintf("# Adopt the event struct (%d)\n\n"+
				"Event plumbing rework across offices: envelopes, routing, delivery "+
				"receipts, retries and the outbox cursor. One call site that mints "+
				"identifiers was touched in passing.\n"+
				strings.Repeat("Envelope routing delivery receipt outbox cursor office.\n", 6), i))
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	times, err := s.LastCommitTimes(ns, proj, []string{stale, corrective})
	require.NoError(t, err)
	require.True(t, times[corrective].After(times[stale]),
		"case precondition: the corrective must be committed strictly later (got stale=%v corrective=%v)",
		times[stale], times[corrective])
	require.Equal(t, librarian.DateLabel(librarian.Hit{Path: stale}),
		librarian.DateLabel(librarian.Hit{Path: corrective}),
		"case precondition: the pair must share a filename date, or this is not a same-day case")

	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: fixedEmbedder{}, Model: "fixed"})
	storagetest.StartVectorWorker(t, s, 0)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		r, verr := s.VectorSearch(context.Background(), ns, proj, "ZQUERY minting", 50)
		if verr == nil && len(r) >= 8 {
			break
		}
		// DERIVED. The RESOLUTION of the sixty-second deadline above, not a wait of its
		// own: 2,469 times testspan.InProcessLatency (81µs, the worst goroutine
		// start-to-run measured in this repository under -race), so it cannot spin, and a
		// three-hundredth of the deadline it polls, so the deadline is what decides.
		time.Sleep(200 * time.Millisecond)
	}
	return s, corrective, stale
}

// unconstrainedPromotes is the rule as it was BEFORE this directive: the newest dated hit
// outside the top-N wins, relevance ignored. It is kept here so the case can show its own
// RED — the same corpus, the same ranked list, the old rule, and the corrective missing.
func unconstrainedPromotes(hits []librarian.Hit, readN int) int {
	if readN <= 0 || readN >= len(hits) {
		return -1
	}
	topBest := 0
	for i := 1; i < readN; i++ {
		if librarian.HitLater(hits[i], hits[topBest]) {
			topBest = i
		}
	}
	best := -1
	for i := readN; i < len(hits); i++ {
		if librarian.DateLabel(hits[i]) == "" {
			continue
		}
		if best < 0 || librarian.HitLater(hits[i], hits[best]) {
			best = i
		}
	}
	if best < 0 || !librarian.HitLater(hits[best], hits[topBest]) {
		return -1
	}
	return best
}

// autoReadSet reproduces what the search tool puts in front of the model. The seat a
// promotion takes comes from the SHIPPED chooser (librarian.SlotEvictee) rather than from
// a hard-coded readN-1, so this case follows the production rule instead of a copy of it.
func autoReadSet(hits []librarian.Hit, readN, promoted int) []string {
	evict := -1
	if promoted >= 0 {
		evict = search.SlotEvictee(readN, slotLater(hits))
	}
	out := make([]string, 0, readN)
	for i := 0; i < readN; i++ {
		p := hits[i].Path
		if i == evict {
			p = hits[promoted].Path
		}
		out = append(out, p)
	}
	return out
}

// TestSlotAcceptance_LaterUnrelatedDocumentsDoNotStealTheSlot is the acceptance case.
// Both directions are asserted from ONE ranked list, so the RED is not a story about a
// previous commit — it is the old rule, run here, failing here.
func TestSlotAcceptance_LaterUnrelatedDocumentsDoNotStealTheSlot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotAcceptance_LaterUnrelatedDocumentsDoNotStealTheSlot")()
	s, corrective, stale := slotAcceptanceCorpus(t)
	defer s.Close()

	c := librariansrc.NewCorpus(s, "acc", "temporal").WithVectorSearch(s)
	hits, err := c.Search(context.Background(), "ZQUERY minting ids collisions", 10)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(hits), 5, "the case needs a set big enough for a slot to exist")

	readN := 3
	if readN > len(hits) {
		readN = len(hits)
	}

	paths := make([]string, len(hits))
	for i, h := range hits {
		simTxt := "-"
		if h.Similarity != nil {
			simTxt = fmt.Sprintf("%.3f", *h.Similarity)
		}
		paths[i] = h.Path
		t.Logf("  %2d  %-10s sim=%-6s %s", i+1, librarian.DateLabel(h), simTxt, h.Path)
	}
	require.Contains(t, paths, corrective, "precondition: the corrective must be retrieved at all")

	// RED — the rule this directive replaces, on this very list.
	oldSet := autoReadSet(hits, readN, unconstrainedPromotes(hits, readN))
	assert.NotContains(t, oldSet, corrective,
		"the case is only meaningful if the OLD rule fails it; old auto-read set = %v", oldSet)

	// GREEN — the shipped rule.
	top, measured := search.SlotSimilarityTop(slotRows(hits))
	require.True(t, measured, "the case must exercise the constrained path, not the fallback")
	newSet := autoReadSet(hits, readN, constrainedPromotes(hits, readN, top, measured))
	assert.Contains(t, newSet, corrective,
		"the corrective must be auto-read; got %v", newSet)

	// Now ASSERTED, where it used to be a recorded limit. Promoting into readN-1 evicted
	// whoever held that seat, and here that was the stale document the correction reverses,
	// so the model read the correction without reading what it corrects — 2026-08-06 §5.3
	// item 2. Since 2026-08-07 the slot spends the temporally OLDEST seat instead, and the
	// stale document is no longer the one given up.
	assert.Contains(t, newSet, stale,
		"the document the corrective corrects must still be read, or the correction is not "+
			"legible as one; auto-read = %v", newSet)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// constrainedPromotes drives the SHIPPED predicate (librarian.SlotEligible) over the same
// selection shape recencySlotSwap uses, which is the closest an out-of-package test can get
// to the production function without exporting it. The bound itself is pinned in-package by
// TestRecencySlotSwap and slot_relevance_test.go.
func constrainedPromotes(hits []librarian.Hit, readN int, top float64, measured bool) int {
	if readN <= 0 || readN >= len(hits) {
		return -1
	}
	topBest := 0
	for i := 1; i < readN; i++ {
		if librarian.HitLater(hits[i], hits[topBest]) {
			topBest = i
		}
	}
	best := -1
	for i := readN; i < len(hits); i++ {
		if !search.SlotEligible(slotRow(hits[i]), top, measured) {
			continue
		}
		if best < 0 || librarian.HitLater(hits[i], hits[best]) {
			best = i
		}
	}
	if best < 0 || !librarian.HitLater(hits[best], hits[topBest]) {
		return -1
	}
	return best
}
