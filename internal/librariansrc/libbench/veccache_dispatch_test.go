package libbench

// The cache forwards the dispatcher surface (2026-08-30, "dispatch the work").
//
// Every gate that indexes a corpus does so through CachingEmbedder, and the index build now
// hands a file's chunks in through llm.Dispatcher.Submit and goes on to the next file. A
// wrapper that offered Embed and EmbedBatch and not Submit would put every gate's build back
// to one request at a time — silently, since the build still completes — and the gates
// would measure a build the server does not run. So: a submission through the cache reaches
// the inner dispatcher AS A SUBMISSION, the hits never reach it, and resolving the handle
// records the misses.

import (
	"context"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// dispatchingStandIn is an inner embedder that is a dispatcher and records which surface
// each request arrived on.
type dispatchingStandIn struct {
	HashEmbedder
	mu        sync.Mutex
	submitted [][]string
	batched   [][]string
}

func (d *dispatchingStandIn) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	d.mu.Lock()
	d.batched = append(d.batched, texts)
	d.mu.Unlock()
	out := make([]*vector.EvaluationVector, 0, len(texts))
	for _, t := range texts {
		v, err := d.Embed(ctx, t)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (d *dispatchingStandIn) Submit(ctx context.Context, texts []string) llm.Pending {
	d.mu.Lock()
	d.submitted = append(d.submitted, append([]string(nil), texts...))
	d.mu.Unlock()
	out := make([]*vector.EvaluationVector, 0, len(texts))
	for _, t := range texts {
		v, err := d.Embed(ctx, t)
		if err != nil {
			return llm.Resolved(nil, err)
		}
		out = append(out, v)
	}
	return llm.Resolved(out, nil)
}

func TestTheCachingEmbedderForwardsSubmit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCachingEmbedderForwardsSubmit")()
	inner := &dispatchingStandIn{}
	cache := NewVectorCache()
	e := NewCachingEmbedder(inner, cache)
	e.SetIdentity("stand-in")
	ctx := context.Background()

	// A first submission: every text is a miss, and the inner sees ONE Submit of them.
	first := e.Submit(ctx, []string{"alpha beta", "gamma delta"})
	vecs, err := first.Resolve(ctx)
	require.NoError(t, err)
	require.Len(t, vecs, 2)
	require.Equal(t, [][]string{{"alpha beta", "gamma delta"}}, inner.submitted,
		"the misses did not reach the inner dispatcher as a submission")
	require.Empty(t, inner.batched, "the cache went through the synchronous surface instead of forwarding Submit")
	hits, misses, entries := cache.Stat()
	require.Equal(t, 0, hits)
	require.Equal(t, 2, misses)
	require.Equal(t, 2, entries, "resolving the handle did not record the misses")

	// A second, partly cached: only the miss is handed in, in its place.
	second := e.Submit(ctx, []string{"gamma delta", "epsilon zeta", "alpha beta"})
	vecs2, err := second.Resolve(ctx)
	require.NoError(t, err)
	require.Len(t, vecs2, 3)
	require.Equal(t, [][]string{{"alpha beta", "gamma delta"}, {"epsilon zeta"}}, inner.submitted)
	require.Equal(t, vecs[1], vecs2[0], "a hit was not served in its caller's position")
	require.Equal(t, vecs[0], vecs2[2])

	// All hits: answered without the inner, and the handle says so — Done closed,
	// Started never.
	third := e.Submit(ctx, []string{"alpha beta"})
	select {
	case <-third.Done():
	default:
		t.Fatalf("an all-hit submission is not resolved from the start")
	}
	select {
	case <-third.Started():
		t.Fatalf("an all-hit submission reports itself as sent")
	default:
	}
	require.Len(t, inner.submitted, 2, "an all-hit submission reached the inner dispatcher")
	t.Logf("inner saw %d submissions and %d batch calls; cache %d hits %d misses %d entries",
		len(inner.submitted), len(inner.batched), func() int { h, _, _ := cache.Stat(); return h }(),
		func() int { _, m, _ := cache.Stat(); return m }(), entries)
}
