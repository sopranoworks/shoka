package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every `context.WithTimeout` here bounds a wait for the in-process index worker to
// finish embedding a fixture corpus against a stand-in embedder that answers immediately —
// no network, no model. What it is really waiting for is a goroutine reaching a channel,
// whose worst measured latency in this repository is testspan.InProcessLatency (81µs under
// -race), plus the store's own WAL drain, whose worst measured value is
// storage.walDrainMeasured (9.581s, from 738 instrumented drains on 2026-09-11). A minute is
// 6.3 times that worst drain and it is a HANG bound, not a budget: a run that is merely slow
// still finishes inside it, and no recorded run has reached it.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// X and AJ: what a caller is told about an index that is not whole (2026-09-02).
//
// Two halves of one fault, and the fault is that both READ AS PROGRESS:
//
//   - X — a sweep that ends a project's pass early used to return before it marked the
//     project ready, so WaitVectorReady waited for a readiness that could never arrive. In
//     a deployment the periodic sweep ends identically every pass and hybrid search says
//     "Semantic index is still building" for the life of the project. (What ENDS a pass
//     early changed on 2026-09-08 — it was three consecutive failures, it is now the
//     endpoint having stopped serving — and X's subject is unaffected by that: it is about
//     an exit that concludes nothing, whichever exit it is.)
//   - AJ — a sweep that COMPLETES marked the project ready whatever failed, and
//     Degraded's four conditions do not include a document that failed to embed. So Z's
//     build ended `112 embedded, 1 failed, ready=true` and every ranking after it was
//     over 112 documents of 113 with nothing but a WARN saying so.
//
// The decision these pin is one number — how many of a project's documents the chunk
// index does not hold — concluded by the sweep at every exit that is not a cancellation,
// returned by the wait, and carried beside Degraded at the door. The argument for why it
// is not Degraded is at HybridSearchResult.Unindexed.

// refusingEmbedder is an endpoint that will not embed. With `refuse` empty it refuses
// everything — the abort case; with `refuse` set it refuses only the texts holding that
// marker, which is one document's worth and is the case that COMPLETES and is short.
//
// It is deliberately neither a BatchEmbedder nor a Dispatcher: one call here is one
// document's chunk there, so what the sweep does with a refusal is not hidden behind a
// batch's own arithmetic.
type refusingEmbedder struct {
	dims   int
	refuse string

	mu    sync.Mutex
	calls int
	// stopped is what the door reports: nil is an endpoint that is serving, however
	// many of its answers are refusals.
	stopped error
	since   time.Time
}

func (e *refusingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.mu.Lock()
	e.calls++
	e.mu.Unlock()
	if e.refuse == "" || strings.Contains(text, e.refuse) {
		return nil, fmt.Errorf("the endpoint refused this text")
	}
	vec := make([]float64, e.dims)
	for i := range vec {
		if i < len(text) {
			vec[i] = float64(text[i]) / 255.0
		}
	}
	return vector.New(vec)
}

// Holding is the door the sweep asks. A refusingEmbedder is ANSWERING by default — a
// refusal is an endpoint being used — so it says it has not stopped serving unless a test
// tells it otherwise, which is the distinction the pass's one early end now rests on.
func (e *refusingEmbedder) Holding() (llm.Failing, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopped == nil {
		return llm.Failing{}, false
	}
	return llm.Failing{Since: e.since, Cause: e.stopped}, true
}

func (e *refusingEmbedder) stopServing(cause error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopped, e.since = cause, time.Now()
}

var (
	_ llm.Embedder = (*refusingEmbedder)(nil)
	_ llm.Held     = (*refusingEmbedder)(nil)
)

// notWholeDocs is a corpus of `n` documents about one subject, of which the ones named in
// `mark` carry an extra word an embedder can be told to refuse. Every document shares the
// query's terms, so the door has something to rank whatever the index holds.
func notWholeDocs(n int, mark map[int]string) map[string]string {
	files := make(map[string]string, n)
	for i := 0; i < n; i++ {
		body := fmt.Sprintf("# Note %d\n\nThe harbour keeps a record of every order it takes, and note %d is one of them.\n", i, i)
		if w, ok := mark[i]; ok {
			body += "\n" + w + " is written here and nowhere else.\n"
		}
		files[fmt.Sprintf("note%d.md", i)] = body
	}
	return files
}

// notWholeStore writes the files, installs the endpoint, and returns the store with NO
// worker started — the pass is the caller's to start, because what each pin is about is
// what one pass leaves behind.
func notWholeStore(t *testing.T, e *refusingEmbedder, files map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range files {
		_, werr := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	// The configuration is installed AFTER the writes, so nothing is enqueued by the
	// write path and the sweep is the only thing that embeds. The one pin that is about
	// the write path installs it first, deliberately.
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: e.dims})
	return s
}

// sweepOnce starts the worker with no periodic sweep and waits for the pass to conclude,
// returning what it left. The wait is bounded so that a pass which never concludes FAILS
// the test rather than hanging the suite — which is the shape X had.
func sweepOnce(t *testing.T, s *FSGitStorage) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, err := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, err,
		"the wait did not return: the pass concluded nothing, so readiness can never arrive (item X)")
	return short
}

// X §4: a project whose files cannot be embedded makes WaitVectorReady RETURN.
//
// The break this exists for is the one the item names: a pass that ends early returning
// before it concludes anything. Under it this test does not fail with a wrong number — it
// fails by running to its own 60-second bound, which is what every caller of this wait had
// to budget for before 2026-09-02.
//
// RE-PINNED 2026-09-08 (open.md CN). It used to pose the early end as THE ABORT AFTER
// THREE CONSECUTIVE FAILURES, and required exactly that: `VectorSweepAborts() == 1` and
// `failed == vectorSweepConsecFailLimit`, over an endpoint that refuses everything. Both
// are gone, and each for its own reason. The count is gone, so there is no limit to stop
// at; and an endpoint that REFUSES everything is not an endpoint that has stopped serving —
// it is answering every request, and the pass now walks the whole corpus and ends
// ordinarily. What poses the early end is the endpoint's DOOR saying it has stopped, which
// is the condition that replaced the count, so that is what this fixture installs. X's
// subject — the wait returns, and it returns the shortfall — is untouched: it was never
// about which exit ends the pass, only that every exit concludes.
func TestAnAbortedSweepLetsTheWaiterGoAndSaysWhatItLeft(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnAbortedSweepLetsTheWaiterGoAndSaysWhatItLeft")()
	files := notWholeDocs(5, nil)
	e := &refusingEmbedder{dims: 4}
	e.stopServing(errors.New("dial tcp 127.0.0.1:1: connect: connection refused"))
	s := notWholeStore(t, e, files)

	short := sweepOnce(t, s)

	// The fixture, before the number is read: this must be the pass that ENDS EARLY and
	// not an ordinary pass that happened to fail everything.
	require.EqualValues(t, 1, s.VectorSweepAborts(),
		"the pass did not end early, so this asserts nothing about the pass that returns early")
	_, _, embedded, _, _, _ := s.VectorCounters()
	require.Zero(t, embedded, "a document was stored by an endpoint that refuses everything")

	assert.Equal(t, len(files), short,
		"the wait returned, but not with the shortfall: the pass stopped at its first file and "+
			"the files it never reached are missing too")
	assert.True(t, s.vectorProjectReady("ns", "proj"),
		"the pass concluded, so the project is no longer 'still building' — which is the sentence "+
			"a deployment used to read for the life of the project")
}

// The complement of the re-pin above, and the reason it needed one: an endpoint that
// REFUSES everything no longer ends a pass at all. It is answering — a refusal is an
// endpoint being used — so the pass walks the whole corpus, hands every document in, and
// concludes short by all of them.
func TestAnEndpointThatRefusesEverythingStillFinishesThePass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnEndpointThatRefusesEverythingStillFinishesThePass")()
	files := notWholeDocs(5, nil)
	s := notWholeStore(t, &refusingEmbedder{dims: 4}, files)

	short := sweepOnce(t, s)

	assert.Zero(t, s.VectorSweepAborts(),
		"the pass was abandoned by a rule that counts refusals, over an endpoint that answered every one")
	assert.Equal(t, len(files), short)
	assert.Zero(t, s.vectorNeverReached("ns", "proj"),
		"the pass reported documents it never looked at, having looked at all of them")
	_, _, _, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), failed,
		"the pass stopped before the corpus: only %d of %d documents were handed in", failed, len(files))
}

// AJ §4: a project with one failed document is distinguishable from a whole one, at the
// DOOR — not by calling a stage, and not by reading the log.
func TestOneUnembeddableDocumentIsToldThroughTheDoor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOneUnembeddableDocumentIsToldThroughTheDoor")()
	files := notWholeDocs(5, map[int]string{3: "quarantine"})
	s := notWholeStore(t, &refusingEmbedder{dims: 4, refuse: "quarantine"}, files)

	short := sweepOnce(t, s)

	// The fixture: this is the case that COMPLETES and is short, not the abort above.
	require.Zero(t, s.VectorSweepAborts(), "the sweep aborted; this is the other case")
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.EqualValues(t, len(files)-1, embedded, "the fixture did not store the other four")
	require.EqualValues(t, 1, failed, "exactly one document must have failed for this to be posed")
	require.Equal(t, 1, short, "the pass concluded, and did not say it was short")

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "harbour order record", "", 10, "", "")
	require.NoError(t, err)

	assert.Equal(t, 1, res.Unindexed,
		"a caller cannot tell this index from a whole one: the answer is over %d documents of %d "+
			"and says nothing", len(files)-1, len(files))
	assert.False(t, res.Degraded,
		"a short index was folded into Degraded, which means a derivation did not run — both "+
			"derivations ran here, and every notice this door writes would be false of this answer")
	assert.Empty(t, res.Notice)
	require.NotEmpty(t, res.Matches, "the answer is empty, so nothing about it is being observed")
}

// AJ §4: the complement — a whole project is not marked short, so the fact above cannot be
// satisfied by a field that is simply always set.
func TestAWholeProjectIsNotMarkedShort(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAWholeProjectIsNotMarkedShort")()
	files := notWholeDocs(5, nil)
	s := notWholeStore(t, &refusingEmbedder{dims: 4, refuse: "never-written-anywhere"}, files)

	short := sweepOnce(t, s)
	require.Zero(t, short)

	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.EqualValues(t, len(files), embedded, "the fixture did not index the whole corpus")
	require.Zero(t, failed)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "harbour order record", "", 10, "", "")
	require.NoError(t, err)
	assert.Zero(t, res.Unindexed, "a whole index was reported short")
	assert.False(t, res.Degraded)

	n, known := s.VectorUnindexed("ns", "proj")
	assert.True(t, known, "a concluded pass must be known, or 'whole' and 'still building' are one answer")
	assert.Zero(t, n)
}

// X and AJ §4: a SECOND pass over the same failing project does not change what a caller
// is told — which is the deployment's case, where the sweep is periodic and every pass
// meets the same document.
func TestASecondPassOverTheSameFailureTellsACallerTheSameThing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASecondPassOverTheSameFailureTellsACallerTheSameThing")()
	for _, tc := range []struct {
		name  string
		mark  map[int]string
		refus string
		short int
	}{
		{name: "one document refused", mark: map[int]string{3: "quarantine"}, refus: "quarantine", short: 1},
		{name: "every document refused", short: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := notWholeDocs(5, tc.mark)
			s := notWholeStore(t, &refusingEmbedder{dims: 4, refuse: tc.refus}, files)
			require.Equal(t, tc.short, sweepOnce(t, s), "the first pass")

			first, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "harbour order record", "", 10, "", "")
			require.NoError(t, err)

			// The second pass, run as the periodic sweep runs it.
			s.reconcileAllVectors(context.Background())
			require.EqualValues(t, 2, s.vecSweepsDone.Load(), "the second pass did not run")

			second, serr := s.SearchFilesHybrid(context.Background(), "ns", "proj", "harbour order record", "", 10, "", "")
			require.NoError(t, serr)
			assert.Equal(t, tc.short, second.Unindexed,
				"the second pass changed what a caller is told about the same corpus and the same failure")
			assert.Equal(t, first.Unindexed, second.Unindexed)
			assert.True(t, s.vectorProjectReady("ns", "proj"),
				"the second pass took readiness away from a project that had it")
		})
	}
}

// X and AJ §4, the other half of the periodic-sweep case: when the document that could
// not be embedded LEAVES the corpus, the next pass says the index is whole again.
//
// It is here because "a second pass does not change what a caller is told" is only half a
// claim: a number that never changes satisfies it too. This is the arm that fails if a
// pass concludes once and then keeps its first answer.
func TestWhenTheFailingDocumentLeavesTheCorpusTheNextPassSaysWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWhenTheFailingDocumentLeavesTheCorpusTheNextPassSaysWhole")()
	files := notWholeDocs(5, map[int]string{3: "quarantine"})
	s := notWholeStore(t, &refusingEmbedder{dims: 4, refuse: "quarantine"}, files)
	require.Equal(t, 1, sweepOnce(t, s), "the first pass must leave the index short")

	// The document the endpoint would not take is removed from the project. It is not
	// one of this project's documents any more, so the index is not short of it.
	require.NoError(t, s.Delete(context.Background(), "sess", "ns", "proj", "note3.md", nil))
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	s.reconcileAllVectors(context.Background())

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "harbour order record", "", 10, "", "")
	require.NoError(t, err)
	assert.Zero(t, res.Unindexed,
		"the pass kept the answer it concluded with once: the corpus lost the document the index "+
			"was short of, and a caller is still being told the index is not whole")
}

// AJ: a document that fails on the WRITE path is the same shortfall arriving outside a
// pass, and it is counted where it happens rather than at the next sweep — which, on a
// store whose sweep interval is 0, never comes.
func TestADocumentThatFailsOnTheWritePathIsCountedToo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentThatFailsOnTheWritePathIsCountedToo")()
	files := notWholeDocs(4, nil)
	e := &refusingEmbedder{dims: 4, refuse: "quarantine"}
	s := notWholeStore(t, e, files)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, err := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, err)
	require.Zero(t, short, "the corpus must start whole for this to observe the write")

	// The write path, with the configuration installed: this enqueues, the worker
	// embeds, and the endpoint refuses.
	_, werr := s.Write(ctx, "sess", "ns", "proj", "late.md",
		"# Late\n\nquarantine is written here and nowhere else.\n", nil)
	require.NoError(t, werr)

	// The wait is on the counter this write moves, not on a clock: the recount happens
	// after the failure is recorded, and both fire the same broadcast.
	deadline := time.Now().Add(60 * time.Second)
	for {
		if n, _ := s.VectorUnindexed("ns", "proj"); n > 0 {
			break
		}
		require.True(t, time.Now().Before(deadline),
			"the write path's failure never reached the count: a caller is told the index is whole "+
				"while a document written to it has no vectors")
		time.Sleep(10 * time.Millisecond)
	}

	res, serr := s.SearchFilesHybrid(ctx, "ns", "proj", "harbour order record", "", 10, "", "")
	require.NoError(t, serr)
	assert.Equal(t, 1, res.Unindexed, "the document the write path could not embed is not counted")
	assert.False(t, res.Degraded)
}
