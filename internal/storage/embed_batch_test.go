package storage

// Batched chunk embedding, and the property that makes it admissible (2026-08-09).
//
// The measurement that motivated this said the backend is 99.7% of an index build and that
// its throughput rises from 7.4 chunks/s at one-request-per-chunk to 9.4 at sixteen. The
// gain is worth taking, but only on one condition: the index must come out IDENTICAL.
// A faster path that indexes differently is a different index, and the difference would
// surface later as a search result nobody could explain.
//
// So the property under test here is not "batching works". It is that the batched path and
// the one-per-request path produce the same chunk spans, the same vectors, and the same
// search results — and that the batched path really did batch, since a fallback that
// silently never engaged would pass an equality test trivially.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// batchTestVector is the ONE definition of "the vector for this text", shared by both the
// batching and the single-only embedders below. Sharing it is what makes the comparison a
// test of the PATH rather than of two implementations that were written to agree.
func batchTestVector(text string, dims int) []float64 {
	vec := make([]float64, dims)
	for i := range vec {
		if i < len(text) {
			vec[i] = float64(text[i]) / 255.0
		}
	}
	if len(vec) > 0 {
		vec[0] = float64(len(text)%251) / 251.0
	}
	return vec
}

// batchingEmbedder offers both surfaces and records the SIZE of every batch, so "one
// request per chunk" and "sixteen per request" are distinguishable in the assertions.
type batchingEmbedder struct {
	dims int

	mu         sync.Mutex
	sizes      []int
	singles    int
	failBatch  error
	failSingle error
}

func (b *batchingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	b.mu.Lock()
	b.singles++
	fail := b.failSingle
	b.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	return vector.New(batchTestVector(text, b.dims))
}

func (b *batchingEmbedder) EmbedBatch(_ context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	// item AD's once-per-config probe (probeConfigOnce) is handed to EmbedBatch, exactly as
	// a file's own windows are — but it is not a file, and this fixture's sizes/singles are
	// a claim about DOCUMENT traffic, so the probe is answered without joining either count.
	if len(texts) > 0 && isTruncationProbeText(texts[0]) {
		vecs := make([]*vector.EvaluationVector, len(texts))
		for i, t := range texts {
			v, err := vector.New(batchTestVector(t, b.dims))
			if err != nil {
				return nil, err
			}
			vecs[i] = v
		}
		return vecs, nil
	}
	b.mu.Lock()
	b.sizes = append(b.sizes, len(texts))
	fail := b.failBatch
	b.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	out := make([]*vector.EvaluationVector, len(texts))
	for i, t := range texts {
		ev, err := vector.New(batchTestVector(t, b.dims))
		if err != nil {
			return nil, err
		}
		out[i] = ev
	}
	return out, nil
}

func (b *batchingEmbedder) stat() (sizes []int, singles int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int(nil), b.sizes...), b.singles
}

// singleOnlyEmbedder deliberately does NOT implement BatchEmbedder, so the fallback path
// is exercised by a type that could not batch even if the caller wanted it to.
type singleOnlyEmbedder struct {
	dims int

	mu    sync.Mutex
	calls int
}

func (o *singleOnlyEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	o.mu.Lock()
	o.calls++
	o.mu.Unlock()
	return vector.New(batchTestVector(text, o.dims))
}

func (o *singleOnlyEmbedder) callCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

// sectionedDoc builds a document with n ATX-heading sections, which the chunker splits into
// n+1 chunks (a title chunk plus one per heading).
func sectionedDoc(title string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nAn opening paragraph about %s.\n", title, title)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "\n## Section %d of %s\n\nThe body of section %d, which says something "+
			"about %s that no other section says.\n", i, title, i, title)
	}
	return b.String()
}

// buildIndexed writes the documents into a fresh store, indexes them with the given
// embedder, and returns the store.
func buildIndexed(t *testing.T, e llm.Embedder, dims int, docs map[string]string) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "batch-test", Dimensions: dims})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	for path, body := range docs {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, body, nil)
		require.NoError(t, err)
	}
	waitForVectorEmbedded(t, s, len(docs))
	return s
}

// snapshotIndex reads every stored chunk of every path: the spans and the vectors. This is
// the index, and it is what must not change.
func snapshotIndex(t *testing.T, s *FSGitStorage, paths []string) map[string][]string {
	t.Helper()
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	out := map[string][]string{}
	for _, p := range paths {
		chunks, err := st.FileChunks(p)
		require.NoError(t, err)
		require.NotEmpty(t, chunks, "no chunks stored for %s", p)
		rows := make([]string, 0, len(chunks))
		for _, c := range chunks {
			rows = append(rows, fmt.Sprintf("%d:%d-%d:%v:%v", c.Part().Ordinal(), c.Span().StartLine, c.Span().EndLine, c.Vector().Values(), c.Vector().Norm()))
		}
		out[p] = rows
	}
	return out
}

// THE PROPERTY: same spans, same vectors, same search results — and the batched run really
// did batch.
func TestEmbedBatch_IndexIsIdenticalToTheOnePerRequestPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_IndexIsIdenticalToTheOnePerRequestPath")()
	const dims = 8
	docs := map[string]string{
		"a.md": sectionedDoc("alpha", 20), // 21 chunks: crosses the batch bound twice
		"b.md": sectionedDoc("beta", 3),   // 4 chunks: one short batch
		// One section, which is divided at its paragraphs (2026-09-06): the heading and the
		// body, two chunks. Until then it was the one chunk its comment named.
		"c.md": "# gamma\n\nA document of one section, divided at its two paragraphs.\n",
	}
	paths := []string{"a.md", "b.md", "c.md"}

	batchEmb := &batchingEmbedder{dims: dims}
	batched := buildIndexed(t, batchEmb, dims, docs)
	singleEmb := &singleOnlyEmbedder{dims: dims}
	single := buildIndexed(t, singleEmb, dims, docs)

	assert.Equal(t, snapshotIndex(t, single, paths), snapshotIndex(t, batched, paths),
		"the batched path must store the same chunk spans and the same vectors")

	// And the batching really happened — otherwise the equality above is trivial.
	sizes, singles := batchEmb.stat()
	assert.Zero(t, singles, "a batching embedder must never be driven one text at a time")
	assert.ElementsMatch(t, []int{16, 5, 4, 2}, sizes,
		"30 chunks over three files in four requests: 21 split 16+5, then 4, then 2")
	assert.Greater(t, singleEmb.callCount(), len(sizes),
		"the fallback path really did send one request per chunk")

	// The search a caller would run returns the same files in the same order.
	for _, q := range []string{"section 7 of alpha", "beta", "gamma single chunk"} {
		wantRes, err := single.VectorSearch(context.Background(), "ns", "proj", q, 10)
		require.NoError(t, err)
		gotRes, err := batched.VectorSearch(context.Background(), "ns", "proj", q, 10)
		require.NoError(t, err)
		assert.Equal(t, wantRes, gotRes, "query %q must return the same results in the same order", q)
	}
}

// The bound is a bound: a file with many chunks is split into requests of at most
// vectorEmbedBatch, never one enormous payload.
func TestEmbedBatch_GroupsAtTheBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_GroupsAtTheBound")()
	const dims = 4
	e := &batchingEmbedder{dims: dims}
	buildIndexed(t, e, dims, map[string]string{"big.md": sectionedDoc("delta", 39)}) // 40 chunks

	sizes, _ := e.stat()
	assert.Equal(t, []int{16, 16, 8}, sizes)
	for _, n := range sizes {
		assert.LessOrEqual(t, n, vectorEmbedBatch)
	}
}

// A batch that fails is RETRIED one request per text, and stores nothing only when that
// fails too (RESTATED 2026-09-04 — narrow-and-retry, open.md BK).
//
// This used to read "a failing batch fails the file, and stores nothing for it". That was
// the behaviour and it was one of the ways a document went missing: the batch surface is
// where a payload is largest, and a backend that refuses a batch it would have taken one at
// a time had the whole file dropped. The narrowing retries per request now
// (embedTextsAttributed), so what the two halves below pin is that a batch-only failure is
// recovered and a failure on both surfaces still stores nothing.
func TestEmbedBatch_AFailedBatchIsRetriedOneAtATime(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_AFailedBatchIsRetriedOneAtATime")()
	const dims = 4
	e := &batchingEmbedder{dims: dims, failBatch: errors.New("backend said no")}

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "batch-test", Dimensions: dims})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "x.md", sectionedDoc("eps", 3), nil)
	require.NoError(t, err)
	waitVecProgress(t, s, func(_, _, emb, _, _, _ int64) bool { return emb >= 1 },
		"timeout waiting for the file to be stored by the per-request retry")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	chunks, ferr := st.FileChunks("x.md")
	require.NoError(t, ferr)
	assert.NotEmpty(t, chunks, "the batch failed and the per-request retry was never made")
	_, _, _, failed, _, _ := s.VectorCounters()
	assert.Zero(t, failed, "the file was called a failure although one request per text worked")
	_, singles := e.stat()
	t.Logf("the batch surface refused; %d single requests carried the file instead", singles)
}

// oversizedBatchEmbedder refuses a WHOLE batch when any one input in it exceeds maxOK
// bytes (one error for the whole call, as a real backend's batch endpoint does), and
// refuses a single Embed the same way. It is open.md item EX's stand-in: on this branch
// the file recovers via embedNarrowed's per-request retry at a narrower width, which is
// the property this test pins.
type oversizedBatchEmbedder struct {
	dims  int
	maxOK int

	mu    sync.Mutex
	calls int
}

func (o *oversizedBatchEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	o.mu.Lock()
	o.calls++
	o.mu.Unlock()
	if len(text) > o.maxOK {
		return nil, errors.New("input too large")
	}
	return vector.New(batchTestVector(text, o.dims))
}

func (o *oversizedBatchEmbedder) EmbedBatch(_ context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	o.mu.Lock()
	o.calls++
	o.mu.Unlock()
	for _, t := range texts {
		if len(t) > o.maxOK {
			return nil, errors.New("input too large")
		}
	}
	out := make([]*vector.EvaluationVector, len(texts))
	for i, t := range texts {
		ev, err := vector.New(batchTestVector(t, o.dims))
		if err != nil {
			return nil, err
		}
		out[i] = ev
	}
	return out, nil
}

func (o *oversizedBatchEmbedder) callCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls
}

// TestVector_OneOversizedInputInABatchStillEmbedsTheWholeFile is open.md item EX's pin.
// A batch containing one input over the endpoint's limit is refused whole — including the
// windows that would otherwise have embedded fine beside it. On this branch (unlike
// `main`, which has no narrowing at all) the refusal triggers embedNarrowed, which retries
// the file's chunks as narrower windows, one request per window, until every window is
// under the limit or the attempts run out. The file must come out fully embedded, at a
// bounded number of requests to the endpoint — not dropped, and not retried forever.
func TestVector_OneOversizedInputInABatchStillEmbedsTheWholeFile(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_OneOversizedInputInABatchStillEmbedsTheWholeFile")()
	const dims = 4
	const maxOK = 200           // the stand-in's own per-request limit
	const configuredWidth = 300 // > maxOK, so the file's ordinary chunking overflows it

	e := &oversizedBatchEmbedder{dims: dims, maxOK: maxOK}

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder:       e,
		Model:          "oversize-test",
		Dimensions:     dims,
		MaxInputTokens: configuredWidth, // rung 1: exact bound, no network asked
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	// One short section (well under maxOK) and one long one (over configuredWidth, so it
	// is windowed at the request width — and every window of it is still over maxOK,
	// which is what makes the whole batch refuse).
	long := strings.Repeat("a persistent paragraph about the subject, unbroken. ", 12) // ~624 bytes
	doc := "# doc\n\nA short opening.\n\n## Long section\n\n" + long + "\n"

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "x.md", doc, nil)
	require.NoError(t, err)
	waitVecProgress(t, s, func(_, _, emb, fail, _, _ int64) bool { return emb+fail >= 1 },
		"timeout waiting for the file to resolve")

	_, _, embedded, failed, _, _ := s.VectorCounters()
	assert.EqualValues(t, 1, embedded, "the file must be embedded, not dropped")
	assert.Zero(t, failed, "narrowing must recover it: this is not a failure")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	chunks, ferr := st.FileChunks("x.md")
	require.NoError(t, ferr)
	assert.NotEmpty(t, chunks, "every chunk of the file must carry at least one stored vector")
	for _, c := range chunks {
		assert.NotNil(t, c.Vector(), "chunk %d carries no vector", c.Part().Ordinal())
	}

	// Bounded, not unbounded: at most one batch attempt plus vectorNarrowAttempts
	// single-request passes, each at most len(windows at that width) requests. The
	// document is small, so a generous fixed ceiling suffices without recomputing the
	// exact window count at each width.
	const generousCeiling = 1 + vectorNarrowAttempts*20
	assert.LessOrEqual(t, e.callCount(), generousCeiling,
		"the stand-in saw %d calls; narrowing must terminate, not loop", e.callCount())
	t.Logf("stand-in saw %d calls to recover one oversized-batch refusal", e.callCount())
}

// TestEmbedBatch_AFailureOnBothSurfacesStoresNothing is the other half: when narrowing and
// retrying cannot get past it either, the file fails and leaves no chunks behind — the
// outcome a failing embed has always had.
func TestEmbedBatch_AFailureOnBothSurfacesStoresNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatch_AFailureOnBothSurfacesStoresNothing")()
	const dims = 4
	e := &batchingEmbedder{dims: dims,
		failBatch:  errors.New("backend said no"),
		failSingle: errors.New("backend said no"),
	}

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "batch-test", Dimensions: dims})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "x.md", sectionedDoc("eps", 3), nil)
	require.NoError(t, err)
	waitVecProgress(t, s, func(_, _, _, fail, _, _ int64) bool { return fail >= 1 },
		"timeout waiting for the failed embed to be counted")

	if st := s.vectorForRead("ns", "proj"); st != nil {
		chunks, ferr := st.FileChunks("x.md")
		require.NoError(t, ferr)
		assert.Empty(t, chunks, "a file whose every request failed must leave no chunks behind")
	}
}
