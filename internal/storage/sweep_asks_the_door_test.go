package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the multi-second `time.After` in every select is a HANG bound on an in-process
// handoff: a sweep goroutine reaching a channel, whose worst measured latency here is
// testspan.InProcessLatency (81µs under -race), after at most one WAL drain, whose worst
// measured value is storage.walDrainMeasured (9.581s, from 738 instrumented drains on
// 2026-09-11). It cannot be reached by a slow pass, only by one that stopped, and no
// recorded run has reached it.
//
// NOT A CEILING — a sub-second `time.After` that follows a negative check is how long the
// test is willing to say the thing did NOT happen. That number is part of the subject.

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// CN and BM: what the sweep stops on, once the pool holds (2026-09-08).
//
// `vectorSweepConsecFailLimit = 3` abandoned a project's pass after three consecutive
// files failed, whatever they failed of. Five kinds of failure of four different kinds of
// cause reached that one count — the endpoint's health, the operator's configuration, one
// document's content, and the project's own store — and stopping was the right response to
// exactly one of them. Worse, "consecutive" counted files HANDED IN, and the content-hash
// skip does not reset a counter, so the rule bit hardest exactly when the index was most
// complete: a corpus of sixty with seven permanently-refused documents finished its first
// build `embedded=53 failedEmbed=7 sweepAborts=0` and then died at three on every pass
// after it. That is BM.
//
// What replaces it is one condition, and the sweep does not compute it: a pass ends early
// only when the ENDPOINT HAS STOPPED SERVING, which the dispatcher observes and the sweep
// asks for (llm.Held). A document the endpoint gave a VERDICT on never stops a pass and is
// not handed in again until its content changes; a document that was NOT SERVED is
// remembered by nothing and the next pass hands it in again. The decision is
// progress/2026-09-08-what-the-sweep-stops-on.md §5; the state it rests on is f9eb3897.

// standInEndpoint is an embedder with a DOOR: it answers what it is told to answer, and it
// answers the one question the sweep now asks — whether it has stopped serving.
//
// It is in this test binary's own process and speaks to nothing. It is deliberately
// neither a BatchEmbedder nor a Dispatcher, so one call here is one document's chunk there
// and what the sweep does with an outcome is not hidden behind a batch's arithmetic.
type standInEndpoint struct {
	dims int

	mu       sync.Mutex
	calls    map[string]int
	verdict  map[string]bool
	unserved map[string]bool
	failing  bool
	since    time.Time
	cause    error
	blocked  chan struct{}
	// refuseFirst is a RUN of refusals at the head of the pass, counted in requests
	// rather than in documents: whichever files the walk hands in first are the ones
	// refused, whatever order the map takes.
	refuseFirst int
}

func newStandInEndpoint(dims int) *standInEndpoint {
	return &standInEndpoint{
		dims:     dims,
		calls:    make(map[string]int),
		verdict:  make(map[string]bool),
		unserved: make(map[string]bool),
	}
}

// errNotServed is a request that never got an answer, in the shape net/http actually
// produces one: *url.Error over *net.OpError over ECONNREFUSED. llm.Served recognises it
// by TYPE, which is the reading this file relies on and does not repeat.
var errNotServed error = &url.Error{
	Op:  "Post",
	URL: "http://127.0.0.1:1/v1/embeddings",
	Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
}

func (e *standInEndpoint) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	// item AD's once-per-config probe (probeConfigOnce) calls Embed exactly as a document
	// does — but it is not a document, and this fixture's refuseFirst/calls are a claim
	// about the PASS's own documents, so the probe is answered without spending either.
	if isTruncationProbeText(text) {
		vec := make([]float64, e.dims)
		for i := range vec {
			if i < len(text) {
				vec[i] = float64(text[i]) / 255.0
			}
		}
		return vector.New(vec)
	}
	e.mu.Lock()
	marker := ""
	for m := range e.calls {
		if strings.Contains(text, m) {
			marker = m
			break
		}
	}
	if marker != "" {
		e.calls[marker]++
	}
	verdict, unserved, blocked := e.verdict[marker], e.unserved[marker], e.blocked
	if e.refuseFirst > 0 {
		e.refuseFirst--
		verdict = true
	}
	e.mu.Unlock()

	if blocked != nil {
		// What a caller sees while the pool holds a job that is not the probe: it
		// waits, on its own context and nothing else. Every held file's request is
		// still outstanding when the endpoint comes back.
		select {
		case <-blocked:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if verdict {
		return nil, fmt.Errorf("the endpoint refused this text")
	}
	if unserved {
		return nil, errNotServed
	}
	vec := make([]float64, e.dims)
	for i := range vec {
		if i < len(text) {
			vec[i] = float64(text[i]) / 255.0
		}
	}
	return vector.New(vec)
}

// Holding is the door. The sweep asks this and reads the answer; it derives nothing.
func (e *standInEndpoint) Holding() (llm.Failing, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.failing {
		return llm.Failing{}, false
	}
	return llm.Failing{Since: e.since, Cause: e.cause}, true
}

var (
	_ llm.Embedder = (*standInEndpoint)(nil)
	_ llm.Held     = (*standInEndpoint)(nil)
)

// track registers a marker so calls carrying it are counted.
func (e *standInEndpoint) track(markers ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range markers {
		if _, ok := e.calls[m]; !ok {
			e.calls[m] = 0
		}
	}
}

func (e *standInEndpoint) answers(kind string, markers ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range markers {
		if _, ok := e.calls[m]; !ok {
			e.calls[m] = 0
		}
		switch kind {
		case "verdict":
			e.verdict[m] = true
		case "unserved":
			e.unserved[m] = true
		}
	}
}

func (e *standInEndpoint) stopsServing(cause error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failing, e.since, e.cause = true, time.Now(), cause
}

func (e *standInEndpoint) holdsCallers() chan struct{} {
	ch := make(chan struct{})
	e.mu.Lock()
	e.blocked = ch
	e.mu.Unlock()
	return ch
}

func (e *standInEndpoint) servesAgain(release chan struct{}) {
	e.mu.Lock()
	e.blocked = nil
	e.failing = false
	e.cause = nil
	e.mu.Unlock()
	close(release)
}

func (e *standInEndpoint) callsFor(marker string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[marker]
}

func (e *standInEndpoint) resetCalls() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for m := range e.calls {
		e.calls[m] = 0
	}
}

// doorMarker is the word document i carries and nothing else does.
func doorMarker(i int) string { return fmt.Sprintf("quaywordxx%02d", i) }

// doorDocs is a corpus of n documents about one subject, each carrying its own marker.
//
// Each document is ONE paragraph and no heading, so the splitter makes one chunk of it and
// one request carries it: a document's cost to the endpoint is then one request, or
// 1 + vectorNarrowAttempts when it is refused, and a count of requests is a count of
// documents. With a heading the same body is TWO chunks — the heading line and the
// paragraph — and a refusal of the first of them is four requests carrying no marker at
// all, which is a fixture counting itself wrong rather than anything about the sweep.
func doorDocs(n int) map[string]string {
	files := make(map[string]string, n)
	for i := 0; i < n; i++ {
		files[fmt.Sprintf("doc%02d.md", i)] = fmt.Sprintf(
			"The harbour keeps a record of every order it takes, and %s names this one.\n",
			doorMarker(i))
	}
	return files
}

// doorStore writes the files and installs the endpoint, with NO worker started: what each
// pin is about is what ONE pass leaves behind, so the pass is the caller's to run.
func doorStore(t *testing.T, e *standInEndpoint, files map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range files {
		_, werr := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	// Installed AFTER the writes, so nothing is enqueued by the write path and the
	// sweep is the only thing that embeds.
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: e.dims})
	return s
}

// pass runs one sweep pass over ns/proj and returns what it concluded with.
func pass(t *testing.T, s *FSGitStorage) (unindexed, neverReached int) {
	t.Helper()
	s.reconcileProjectVectors(context.Background(), "ns", "proj")
	n, known := s.VectorUnindexed("ns", "proj")
	require.True(t, known, "the pass did not conclude, so it says nothing about what it left")
	return n, s.vectorNeverReached("ns", "proj")
}

// §3.1: a pass over a failing endpoint does not abandon the project. The door holds, the
// sweep waits, and when the endpoint is served again the held files are written.
//
// This is the case the count was written for and the case it handled worst: an endpoint
// that comes back. The pool holds every caller whose job is not the probe, so what the
// sweep meets is not a refusal but a wait — and a wait is not a failure, so nothing here
// even reaches the sweep's stop rule.
func TestAPassOverAFailingEndpointDoesNotAbandonTheProject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPassOverAFailingEndpointDoesNotAbandonTheProject")()
	files := doorDocs(6)
	e := newStandInEndpoint(4)
	for i := range 6 {
		e.track(doorMarker(i))
	}
	s := doorStore(t, e, files)

	release := e.holdsCallers()
	e.stopsServing(fmt.Errorf("dial tcp 127.0.0.1:1: connect: connection refused"))

	done := make(chan [2]int, 1)
	go func() {
		s.reconcileProjectVectors(context.Background(), "ns", "proj")
		n, _ := s.VectorUnindexed("ns", "proj")
		done <- [2]int{n, s.vectorNeverReached("ns", "proj")}
	}()

	// The fixture, before anything is read: the pass must actually be waiting, or what
	// follows observes a pass that never met a failing endpoint at all.
	select {
	case got := <-done:
		t.Fatalf("the pass did not wait for the endpoint; it concluded unindexed=%d never_reached=%d", got[0], got[1])
	case <-time.After(200 * time.Millisecond):
	}
	_, known := s.VectorUnindexed("ns", "proj")
	require.False(t, known, "the pass concluded while the endpoint was still holding its callers")

	e.servesAgain(release)

	var got [2]int
	select {
	case got = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the pass never finished after the endpoint was served again")
	}

	assert.Zero(t, got[0], "the endpoint came back and the held files were not written")
	assert.Zero(t, got[1], "the pass reported documents it never reached, having reached all of them")
	assert.Zero(t, s.VectorSweepAborts(), "the project was abandoned over an endpoint that came back")
	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, len(files), embedded, "the whole corpus was not written")
	assert.Zero(t, failed)
}

// §3.2: three consecutive refusals do not end a pass — the complement of what went.
//
// Posed with EVERY document refused, so that whatever order the walk takes there are three
// in a row: under the count this aborted at the third file, having asked the endpoint
// 3 × (1 + vectorNarrowAttempts) times and left the rest of the corpus unlooked-at. The
// endpoint is answering here — it is refusing, which is an endpoint being used — and its
// door says it has not stopped serving.
func TestThreeConsecutiveRefusalsDoNotEndAPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThreeConsecutiveRefusalsDoNotEndAPass")()
	files := doorDocs(6)
	e := newStandInEndpoint(4)
	for i := range 6 {
		e.answers("verdict", doorMarker(i))
	}
	s := doorStore(t, e, files)

	unindexed, neverReached := pass(t, s)

	assert.Zero(t, s.VectorSweepAborts(),
		"the pass was abandoned by a rule that counts refusals; the endpoint answered every one of them")
	assert.Zero(t, neverReached, "the pass stopped short: it never looked at %d of the corpus", neverReached)
	assert.Equal(t, len(files), unindexed, "the index holds a document the endpoint refused")
	for i := range 6 {
		assert.Positive(t, e.callsFor(doorMarker(i)),
			"document %d was never handed in: the pass stopped before it", i)
	}
}

// §3.1 again, positively: when the endpoint HAS stopped serving, the pass ends there and
// says how much of the project it never looked at.
//
// This is the one condition that ends a pass early, and the sweep does not compute it: the
// door is asked and the answer is read. Under a break that stops asking, the pass walks
// the whole corpus against a dead endpoint at four requests a document.
func TestAnEndpointThatStoppedServingEndsThePass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnEndpointThatStoppedServingEndsThePass")()
	files := doorDocs(10)
	e := newStandInEndpoint(4)
	for i := range 10 {
		e.answers("unserved", doorMarker(i))
	}
	s := doorStore(t, e, files)
	e.stopsServing(errNotServed)

	unindexed, neverReached := pass(t, s)

	assert.EqualValues(t, 1, s.VectorSweepAborts(),
		"the pass ran on against an endpoint that had stopped serving")
	assert.Equal(t, len(files), unindexed)
	assert.Equal(t, len(files)-1, neverReached,
		"the pass stopped at its first file, so it never reached the other %d", len(files)-1)

	handed := 0
	for i := range 10 {
		if e.callsFor(doorMarker(i)) > 0 {
			handed++
		}
	}
	assert.Equal(t, 1, handed, "the pass kept handing documents to an endpoint that had stopped serving")
}

// §3.3: a file the endpoint gave a VERDICT on is not handed in again — and is handed in
// again the moment its content changes.
//
// Both halves in one pin, because the first alone is satisfied by never submitting
// anything. What is remembered is the content, not the file: the same rule the store's own
// hash skip applies to a document it HOLDS, applied to one it does not.
func TestAVerdictIsNotHandedInAgainUntilTheContentChanges(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAVerdictIsNotHandedInAgainUntilTheContentChanges")()
	files := doorDocs(4)
	e := newStandInEndpoint(4)
	for i := range 4 {
		e.track(doorMarker(i))
	}
	e.answers("verdict", doorMarker(2))
	s := doorStore(t, e, files)

	unindexed, _ := pass(t, s)
	require.Equal(t, 1, unindexed, "the fixture did not leave exactly one document out of the index")
	require.Positive(t, e.callsFor(doorMarker(2)), "the refused document was never handed in")

	e.resetCalls()
	unindexedAgain, neverReached := pass(t, s)

	assert.Zero(t, e.callsFor(doorMarker(2)),
		"the endpoint was asked again about content it had already given its verdict on")
	for i := range 4 {
		if i == 2 {
			continue
		}
		assert.Zero(t, e.callsFor(doorMarker(i)), "an unchanged indexed document was re-embedded")
	}
	assert.Equal(t, 1, unindexedAgain, "the skipped document stopped being counted as missing")
	assert.Zero(t, neverReached)

	// The content changes: the verdict was about the old content and says nothing about
	// this one, so it is handed in again.
	e.mu.Lock()
	delete(e.verdict, doorMarker(2))
	e.mu.Unlock()
	_, werr := s.WriteFileVersioned("ns", "proj", "doc02.md",
		"The harbour rewrote this order entirely, and "+doorMarker(2)+" still names it.\n", "")
	require.NoError(t, werr)
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	e.resetCalls()
	unindexedNow, _ := pass(t, s)
	assert.Positive(t, e.callsFor(doorMarker(2)),
		"a document whose content changed was still held back by the endpoint's verdict on the old content")
	assert.Zero(t, unindexedNow, "the rewritten document was not indexed")
}

// §3.4: a file that was NOT SERVED is handed in again by the next pass, as before.
//
// The two classes must not blur, and this is the arm that fails if they do: nothing about
// a request that never got an answer says anything about the document, so remembering it
// would be remembering the endpoint's weather as a property of the file.
func TestAFileThatWasNotServedIsHandedInAgain(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFileThatWasNotServedIsHandedInAgain")()
	files := doorDocs(4)
	e := newStandInEndpoint(4)
	for i := range 4 {
		e.track(doorMarker(i))
	}
	e.answers("unserved", doorMarker(2))
	s := doorStore(t, e, files)

	unindexed, _ := pass(t, s)
	require.Equal(t, 1, unindexed)
	require.Zero(t, s.VectorSweepAborts(), "the door never said the endpoint had stopped; this must not be the abort")

	e.resetCalls()
	pass(t, s)
	assert.Positive(t, e.callsFor(doorMarker(2)),
		"a document the endpoint never answered about was remembered as though it had")
}

// §3.5: BM's own case. A project whose healthy files are already indexed and whose refused
// files are adjacent in the pass's order COMPLETES rather than dying at three.
//
// The measurement BM records is two lines from one corpus: the first build
// `embedded=53 failedEmbed=7 sweepAborts=0`, and every pass after it
// `embedded=0 failedEmbed=3 sweepAborts=1`. They differ because the content-hash skip does
// not reset a consecutive counter, so the fifty-three successes stopped separating the
// seven failures the moment they were in the index.
func TestBMTheSecondPassOverAnIndexedProjectCompletes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBMTheSecondPassOverAnIndexedProjectCompletes")()
	files := doorDocs(10)
	e := newStandInEndpoint(4)
	for i := range 10 {
		e.track(doorMarker(i))
	}
	// Three documents the endpoint will not take, and seven it will.
	e.answers("verdict", doorMarker(4), doorMarker(5), doorMarker(6))
	s := doorStore(t, e, files)

	unindexed, neverReached := pass(t, s)
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.EqualValues(t, 7, embedded, "the fixture did not index the seven healthy documents")
	require.EqualValues(t, 3, failed)
	require.Equal(t, 3, unindexed)
	require.Zero(t, neverReached)
	require.Zero(t, s.VectorSweepAborts(), "the FIRST build aborted, so the second pass is not what is being observed")

	// The second pass: the seven are hash-skipped and nothing separates the three.
	e.resetCalls()
	unindexedAgain, neverReachedAgain := pass(t, s)

	assert.Zero(t, s.VectorSweepAborts(),
		"the project died at three on the pass AFTER the one that indexed it — BM, exactly")
	assert.Equal(t, 3, unindexedAgain, "the second pass changed what a caller is told about the same corpus")
	assert.Zero(t, neverReachedAgain, "the second pass stopped short of the corpus")
	_, _, embeddedAgain, failedAgain, _, _ := s.VectorCounters()
	assert.EqualValues(t, 7, embeddedAgain, "an unchanged indexed document was embedded again")
	assert.EqualValues(t, 3, failedAgain, "the refused documents were handed to the endpoint a second time")
}

// §3.6: the two counts are distinguishable. A pass short by two reports one shape, a pass
// that stopped reports another, and neither can be derived from the other.
//
// This is what answers §3 of the decision note: one number over two facts left a reader
// unable to tell a SHORT index from one that STOPPED BEING BUILT, and the size of the
// number settles nothing — a large one is a pass that stopped early or a finished pass over
// a corpus the endpoint refused document by document.
func TestTheTwoCountsAreDistinguishable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTwoCountsAreDistinguishable")()
	short := func(t *testing.T) (int, int) {
		files := doorDocs(10)
		e := newStandInEndpoint(4)
		for i := range 10 {
			e.track(doorMarker(i))
		}
		e.answers("verdict", doorMarker(3), doorMarker(8))
		return pass(t, doorStore(t, e, files))
	}
	stopped := func(t *testing.T) (int, int) {
		files := doorDocs(10)
		e := newStandInEndpoint(4)
		for i := range 10 {
			e.answers("unserved", doorMarker(i))
		}
		s := doorStore(t, e, files)
		e.stopsServing(errNotServed)
		return pass(t, s)
	}

	shortUnindexed, shortNeverReached := short(t)
	stoppedUnindexed, stoppedNeverReached := stopped(t)

	assert.Equal(t, 2, shortUnindexed, "a pass that considered every document is short by its refusals")
	assert.Zero(t, shortNeverReached, "a pass that considered every document reached all of them")

	assert.Equal(t, 10, stoppedUnindexed)
	assert.Equal(t, 9, stoppedNeverReached, "a pass that stopped must say how much of the project it never looked at")

	assert.NotEqual(t, stoppedUnindexed, stoppedNeverReached,
		"the second count is the first by another name, so it adds nothing a reader can use")
	assert.NotEqual(t, shortNeverReached, stoppedNeverReached,
		"the two passes are indistinguishable in the fact that distinguishes them")
}

// §3.7: a reconfiguration discards the verdict record with the store.
//
// What invalidates the record is what invalidates the store, and firstDiff is already the
// place that decides it: a changed model, provider, bound or schema makes every one of the
// endpoint's answers an answer from a different endpoint, so the store is discarded and
// everything is embedded again — the refused documents included.
func TestAReconfigurationDiscardsTheVerdictRecord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReconfigurationDiscardsTheVerdictRecord")()
	files := doorDocs(4)
	e := newStandInEndpoint(4)
	for i := range 4 {
		e.track(doorMarker(i))
	}
	e.answers("verdict", doorMarker(2))
	s := doorStore(t, e, files)

	unindexed, _ := pass(t, s)
	require.Equal(t, 1, unindexed)
	e.resetCalls()
	pass(t, s)
	require.Zero(t, e.callsFor(doorMarker(2)), "the verdict was not recorded, so its discard is not what is observed")

	// A build condition changes. The endpoint now takes what it refused.
	e.mu.Lock()
	delete(e.verdict, doorMarker(2))
	e.mu.Unlock()
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: e, Model: "test-model", Dimensions: 4, Provider: "a-different-provider",
	})

	e.resetCalls()
	unindexedNow, _ := pass(t, s)

	assert.Positive(t, e.callsFor(doorMarker(2)),
		"the verdict outlived the store it was recorded beside: a document is being held back "+
			"by an answer a different configuration gave")
	assert.Zero(t, unindexedNow, "the rebuild did not index the whole corpus")
	for i := range 4 {
		assert.Positive(t, e.callsFor(doorMarker(i)), "document %d was not re-embedded by the rebuild", i)
	}
}

// CN's own *proved closed by*: a stand-in that refuses a RUN of files at the head of a pass
// and then serves, where the pass at the tree with the count aborts and the pass here writes
// every file the endpoint serves.
//
// The run is counted in REQUESTS, not documents, because `files` is a map and the loop ranges
// it: which documents are handed in first is that pass's own iteration order, which is also
// why the count it replaces abandoned a different three every five minutes. Three documents'
// worth is 3 × (1 + vectorNarrowAttempts) — the derived width plus the narrowing's bounded
// attempts, the price embedNarrowed's comment states and TestVector_ARefusingEndpointCosts…
// counts.
func TestARunOfRefusalsAtTheHeadOfAPassDoesNotStopTheRest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARunOfRefusalsAtTheHeadOfAPassDoesNotStopTheRest")()
	const corpus = 8
	const refusedDocs = 3

	files := doorDocs(corpus)
	e := newStandInEndpoint(4)
	for i := range corpus {
		e.track(doorMarker(i))
	}
	e.mu.Lock()
	e.refuseFirst = refusedDocs * (1 + vectorNarrowAttempts)
	e.mu.Unlock()
	s := doorStore(t, e, files)

	unindexed, neverReached := pass(t, s)

	assert.Zero(t, s.VectorSweepAborts(),
		"the project was abandoned after a run of refusals, by a rule that counts them")
	assert.Zero(t, neverReached,
		"the pass stopped after the run: %d of the corpus were never looked at", neverReached)
	assert.Equal(t, refusedDocs, unindexed,
		"the index is short by something other than the documents the endpoint refused")

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, corpus-refusedDocs, embedded,
		"the endpoint served %d documents after the run and the pass wrote %d of them",
		corpus-refusedDocs, embedded)
	assert.EqualValues(t, refusedDocs, failed)
	for i := range corpus {
		assert.Positive(t, e.callsFor(doorMarker(i)),
			"document %d was never handed in: the pass stopped before it", i)
	}
}

// TestTheWritePathMeetsAHeldEndpointTheSameWayTheSweepDoes is open.md item DL's pin.
//
// The sweep asks llm.Held and stops the REST of a pass rather than spending a request
// plus vectorNarrowAttempts more against an endpoint that has already stopped serving.
// The write path had no such rule at all: each queued file cost one request set
// regardless. This asks the same question before the write path's own attempt, so a
// held endpoint costs a queued file nothing rather than 1+vectorNarrowAttempts requests.
func TestTheWritePathMeetsAHeldEndpointTheSameWayTheSweepDoes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWritePathMeetsAHeldEndpointTheSameWayTheSweepDoes")()
	const corpus = 5
	files := doorDocs(corpus)
	e := newStandInEndpoint(4)
	for i := range corpus {
		e.track(doorMarker(i))
	}
	e.stopsServing(errNotServed)

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	// Installed BEFORE the writes, unlike doorStore: the write path is what is under
	// test here, so its enqueue must fire.
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: e.dims})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	for p, body := range files {
		_, werr := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	// The write path's own enqueue is asynchronous; give it a moment to have drained the
	// queue (or not, which is exactly what this test checks) rather than racing it.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if enq, _, _, _, _, _ := s.VectorCounters(); enq >= corpus {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.Zero(t, embedded, "nothing should have embedded against a held endpoint")
	assert.Zero(t, failed, "a held endpoint gives no verdict, so nothing here is a failure")
	handed := 0
	for i := range corpus {
		if e.callsFor(doorMarker(i)) > 0 {
			handed++
		}
	}
	assert.Zero(t, handed,
		"the write path sent %d of %d queued files to an endpoint that had already stopped serving",
		handed, corpus)

	// And it recovers: once the endpoint serves again, the files it never sent are still
	// only in the WORKING TREE's queue, not the store — the next sweep picks them up.
	e.servesAgain(make(chan struct{}))
	unindexed, _ := pass(t, s)
	assert.Zero(t, unindexed, "the sweep did not pick up what the held write path left behind")
}
