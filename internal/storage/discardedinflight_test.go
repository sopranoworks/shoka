package storage

// TestVector_AnAbortDiscardsTheHeldPrefixAndCountsIt is open.md item DJ: the sweep hands a
// file's chunks to the dispatcher and goes on to the next, so a PREFIX of files is always
// dispatched-but-unwritten. When the endpoint stops serving mid-pass, every early return
// cancels `sctx`, aborting every request still held — including ones the endpoint had
// already served — and until now nothing counted them.
//
// Proved with a dispatcher that admits every file's request at once and holds each until
// released (so a prefix genuinely accumulates), releasing the first as SERVED and the
// second as a REFUSAL that makes the door report the endpoint has stopped — at which point
// two more files are still held, never released, and are what the abort discards.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// discardHeldRequest is one submission this test's dispatcher holds.
type discardHeldRequest struct {
	text    string
	release chan struct{}
	done    chan struct{}
	vec     *vector.EvaluationVector
	err     error
}

func (r *discardHeldRequest) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	select {
	case <-r.done:
		if r.err != nil {
			return nil, r.err
		}
		return []*vector.EvaluationVector{r.vec}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (r *discardHeldRequest) Done() <-chan struct{}    { return r.done }
func (r *discardHeldRequest) Started() <-chan struct{} { return r.done }

// releaseOK resolves the request as served, with a real vector.
func (r *discardHeldRequest) releaseOK(dims int) {
	vec := make([]float64, dims)
	for i := range vec {
		if i < len(r.text) {
			vec[i] = float64(r.text[i]) / 255.0
		}
	}
	v, err := vector.New(vec)
	if err != nil {
		panic(err) // fixture bug, not a subject of this test
	}
	r.vec = v
	close(r.done)
}

// releaseErr resolves the request as a refusal.
func (r *discardHeldRequest) releaseErr(err error) {
	r.err = err
	close(r.done)
}

// discardDoorDispatcher admits every Submit at once (nothing here ever blocks a caller
// deciding whether to hand in the NEXT file — matching what item DJ's own text says the
// sweep now does) and holds each request until the test releases it. It is also the door:
// Holding() answers what the test has told it, controlled independently of any one
// request's own outcome, exactly as the real dispatcher and the real pool are two
// different objects behind one embedder value in production.
type discardDoorDispatcher struct {
	dims int

	mu      sync.Mutex
	byText  map[string]*discardHeldRequest
	order   []*discardHeldRequest
	failing bool
	since   time.Time
	cause   error
}

func newDiscardDoorDispatcher(dims int) *discardDoorDispatcher {
	return &discardDoorDispatcher{dims: dims, byText: map[string]*discardHeldRequest{}}
}

func (d *discardDoorDispatcher) Submit(_ context.Context, texts []string) llm.Pending {
	// item AD's own once-per-config probe (probeConfigOnce) travels through this SAME
	// Submit, exactly as a file's chunks do — but it is not a file, so it is answered at
	// once rather than joining the held prefix this test's counts and indices are about.
	if len(texts) > 0 && isTruncationProbeText(texts[0]) {
		vecs := make([]*vector.EvaluationVector, len(texts))
		for i, t := range texts {
			v, err := vector.New(batchTestVector(t, d.dims))
			if err != nil {
				return llm.Resolved(nil, err)
			}
			vecs[i] = v
		}
		return llm.Resolved(vecs, nil)
	}
	// This fixture's files are one chunk each at the derived width, so one Submit
	// carries one text; asserted rather than assumed.
	if len(texts) != 1 {
		panic(fmt.Sprintf("discardDoorDispatcher: fixture assumption broken, got %d texts", len(texts)))
	}
	r := &discardHeldRequest{text: texts[0], release: make(chan struct{}), done: make(chan struct{})}
	d.mu.Lock()
	d.byText[texts[0]] = r
	d.order = append(d.order, r)
	d.mu.Unlock()
	return r
}

func (d *discardDoorDispatcher) Embed(_ context.Context, _ string) (*vector.EvaluationVector, error) {
	// Reached only by embedNarrowed's own retries on a request that already came back
	// an error — not this test's subject, so it fails at once rather than blocking.
	return nil, errors.New("endpoint refuses narrowing too")
}

func (d *discardDoorDispatcher) Holding() (llm.Failing, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.failing {
		return llm.Failing{}, false
	}
	return llm.Failing{Since: d.since, Cause: d.cause}, true
}

func (d *discardDoorDispatcher) stopsServing(cause error) {
	d.mu.Lock()
	d.failing, d.since, d.cause = true, time.Now(), cause
	d.mu.Unlock()
}

// waitForSubmissions blocks until n requests have been submitted.
func (d *discardDoorDispatcher) waitForSubmissions(t *testing.T, n int, within time.Duration) {
	t.Helper()
	// DERIVED: the caller's own bound, passed as within; each caller names how long its fixture should need to
	// admit its submissions and the wait fails the test rather than outlasting it.
	deadline := time.After(within)
	for {
		d.mu.Lock()
		got := len(d.order)
		d.mu.Unlock()
		if got >= n {
			return
		}
		select {
		// DERIVED: a poll interval for the submission count; the bound is the within deadline above, not this.
		case <-time.After(2 * time.Millisecond):
		case <-deadline:
			t.Fatalf("only %d of %d files were submitted before the wait ran out", got, n)
		}
	}
}

func (d *discardDoorDispatcher) nth(i int) *discardHeldRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.order[i]
}

var (
	_ llm.Embedder   = (*discardDoorDispatcher)(nil)
	_ llm.Dispatcher = (*discardDoorDispatcher)(nil)
	_ llm.Held       = (*discardDoorDispatcher)(nil)
)

func TestVector_AnAbortDiscardsTheHeldPrefixAndCountsIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_AnAbortDiscardsTheHeldPrefixAndCountsIt")()
	files := doorDocs(4)
	d := newDiscardDoorDispatcher(4)
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range files {
		_, werr := s.WriteFileVersioned("ns", "proj", p, body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: d, Model: "test-model", Dimensions: d.dims})

	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	done := make(chan struct{})
	go func() {
		s.reconcileProjectVectors(context.Background(), "ns", "proj")
		close(done)
	}()

	// All four files are dispatched at once — none released yet, so all four are the
	// "prefix" this pass is holding, exactly as item DJ describes.
	d.waitForSubmissions(t, 4, 10*time.Second)

	// The SECOND file is served FIRST, while the first is still outstanding: the
	// endpoint answered it, and it sits unwritten behind the first because the sweep
	// writes strictly in submission order (oldest first) and cannot reach it yet. This
	// is the exact fact item DJ names: a held file the endpoint has already served.
	d.nth(1).releaseOK(d.dims)

	// The FIRST file (the one actually blocking the queue) now refuses, and only now
	// does the door report the endpoint has stopped.
	d.stopsServing(errors.New("dial tcp 127.0.0.1:1: connect: connection refused"))
	d.nth(0).releaseErr(errors.New("the endpoint refused this request"))

	// Files 1 (already served, above), 2 and 3 are what the abort discards when `sctx`
	// cancels on the way out — three files, none of them written.

	select {
	case <-done:
	// DERIVED: a hang bound for a pass that must conclude as soon as the abort cancels sctx; all the fixture's
	// requests are already released or failed, so reaching it means the pass is stuck and the test fails.
	case <-time.After(30 * time.Second):
		t.Fatal("the pass never concluded after the endpoint stopped serving")
	}

	require.EqualValues(t, 1, s.VectorSweepAborts(), "the pass did not abort on the endpoint stopping")

	// The log line this fix adds: the three files still held when the abort fired.
	require.Contains(t, logs.String(), "discarded_in_flight=3",
		"the abort must count the held prefix it discards, not just the failure that triggered it: %s", logs.String())

	// And the second file's already-served vectors are confirmed lost too — the defect
	// this item is about, not merely the log line: nothing wrote it, because `sctx`
	// cancelled before the sweep ever got back around to it.
	_, _, embedded, _, _, _ := s.VectorCounters()
	require.Zero(t, embedded,
		"a file's vectors were already back when the abort fired, and the sweep discarded them anyway")
}

// doorDocs is internal/storage/sweep_asks_the_door_test.go's own; lockedBuffer is
// internal/storage/narrowandretry_test.go's — reused here rather than duplicated.
