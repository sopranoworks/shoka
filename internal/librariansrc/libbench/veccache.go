package libbench

// A vector cache for repeated corpus builds (2026-08-09).
//
// An embedding is a pure function of the model and the text. Indexing the same corpus twice
// recomputes 5385 of them for 675 seconds and arrives at the same numbers, which is the
// single largest avoidable cost in a matrix run.
//
// THE KEY. 3703efa already worked out what determines a stored vector, and the answer is
// its BuildConditions: schema, chunker version, max_bytes, embed_input_version, provider,
// base_url, model and model_identity. Most of those determine which TEXT is embedded rather
// than what the model does with it — the chunker version and max_bytes decide the chunk
// boundaries, embed_input_version decides what wrapping the text gets — and this cache sits
// BELOW all of them, at the Embedder, where it sees the final text after every one of those
// has had its say. So the exact text is the whole of that half of the key.
//
// What is left is the model, and there the answer is model_identity and nothing weaker: the
// derived identity that the index rebuild itself compares on, carrying a local endpoint's
// weights DIGEST rather than just its tag. A cache keyed on the model name would serve a
// vector from the old weights after `ollama pull` replaced them under the same tag, and
// nothing downstream could tell.
//
// The cache FAILS CLOSED. Until an identity is set it neither serves nor stores, so a caller
// that forgot to supply one recomputes rather than silently keying everything together.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// VectorCache holds embeddings keyed on (model identity, exact text). It is safe for
// concurrent use and is meant to outlive a single corpus, which is the point: a second
// configuration over the same corpus text pays nothing.
type VectorCache struct {
	mu   sync.RWMutex
	m    map[string]*vector.EvaluationVector
	hits int
	miss int
}

// NewVectorCache returns an empty cache.
func NewVectorCache() *VectorCache {
	return &VectorCache{m: map[string]*vector.EvaluationVector{}}
}

func vectorCacheKey(identity, text string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(identity))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *VectorCache) get(key string) (*vector.EvaluationVector, bool) {
	c.mu.RLock()
	v, ok := c.m[key]
	c.mu.RUnlock()
	return v, ok
}

func (c *VectorCache) put(key string, v *vector.EvaluationVector) {
	c.mu.Lock()
	c.m[key] = v
	c.mu.Unlock()
}

func (c *VectorCache) note(hit bool) {
	c.mu.Lock()
	if hit {
		c.hits++
	} else {
		c.miss++
	}
	c.mu.Unlock()
}

// Stat returns hits, misses and the number of distinct vectors held.
func (c *VectorCache) Stat() (hits, misses, entries int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hits, c.miss, len(c.m)
}

// HitRate is hits / (hits + misses); 0 when nothing has been asked for.
func (c *VectorCache) HitRate() float64 {
	h, m, _ := c.Stat()
	if h+m == 0 {
		return 0
	}
	return float64(h) / float64(h+m)
}

// CachingEmbedder serves embeddings from a VectorCache and forwards the misses. It offers
// the batch surface whenever the wrapped embedder does — a wrapper exposing only Embed
// would hide the array input from the indexer's type assertion and quietly undo 2f988cf.
type CachingEmbedder struct {
	inner    llm.Embedder
	cache    *VectorCache
	mu       sync.RWMutex
	identity string
}

// NewCachingEmbedder wraps inner. The identity may be set later — see SetIdentity — because
// the derived model identity is only available once the store has been configured, and the
// store has to be configured with the embedder.
func NewCachingEmbedder(inner llm.Embedder, cache *VectorCache) *CachingEmbedder {
	return &CachingEmbedder{inner: inner, cache: cache}
}

// SetIdentity supplies the derived model identity. Call it before any indexing starts;
// until it is set the cache is inert, so a caller who forgets recomputes everything rather
// than pooling two models' vectors under one key.
func (e *CachingEmbedder) SetIdentity(identity string) {
	e.mu.Lock()
	e.identity = identity
	e.mu.Unlock()
}

func (e *CachingEmbedder) id() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.identity
}

func (e *CachingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	identity := e.id()
	if identity == "" {
		return e.inner.Embed(ctx, text)
	}
	key := vectorCacheKey(identity, text)
	if v, ok := e.cache.get(key); ok {
		e.cache.note(true)
		return v, nil
	}
	e.cache.note(false)
	v, err := e.inner.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	e.cache.put(key, v)
	return v, nil
}

// EmbedBatch serves the hits from the cache and sends only the misses on, preserving the
// caller's order. A partially-cached batch is the normal case on a second run of a
// configuration whose corpus changed a little.
func (e *CachingEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	batcher, canBatch := e.inner.(llm.BatchEmbedder)
	identity := e.id()
	if identity == "" {
		if !canBatch {
			return nil, errNoBatch
		}
		return batcher.EmbedBatch(ctx, texts)
	}

	out := make([]*vector.EvaluationVector, len(texts))
	var missIdx []int
	var missTexts []string
	for i, t := range texts {
		if v, ok := e.cache.get(vectorCacheKey(identity, t)); ok {
			out[i] = v
			e.cache.note(true)
			continue
		}
		e.cache.note(false)
		missIdx = append(missIdx, i)
		missTexts = append(missTexts, t)
	}
	if len(missTexts) == 0 {
		return out, nil
	}
	if !canBatch {
		for n, i := range missIdx {
			v, err := e.inner.Embed(ctx, missTexts[n])
			if err != nil {
				return nil, err
			}
			out[i] = v
			e.cache.put(vectorCacheKey(identity, missTexts[n]), v)
		}
		return out, nil
	}
	vecs, err := batcher.EmbedBatch(ctx, missTexts)
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(missTexts) {
		return nil, errShortBatch
	}
	for n, i := range missIdx {
		out[i] = vecs[n]
		e.cache.put(vectorCacheKey(identity, missTexts[n]), vecs[n])
	}
	return out, nil
}

// StatedInputCapacity forwards to inner when it can answer, and reports nothing otherwise —
// the same forwarding EmbedBatch and Submit do for their own optional capabilities, and for
// the same reason (open.md item BP): a wrapper exposing only Embed/EmbedBatch would silently
// drop llm.InputCapacityAsker, and deriveInputBound would fall straight to the blind resting
// width for every corpus built through this cache, with nothing red to say so.
func (e *CachingEmbedder) StatedInputCapacity(ctx context.Context) llm.InputCapacity {
	if a, ok := e.inner.(llm.InputCapacityAsker); ok {
		return a.StatedInputCapacity(ctx)
	}
	return llm.InputCapacity{Source: llm.InputSourceNone}
}

// ProbeInputCapacity forwards for the same reason StatedInputCapacity does.
func (e *CachingEmbedder) ProbeInputCapacity(ctx context.Context, probeBytes int) llm.InputCapacity {
	if a, ok := e.inner.(llm.InputCapacityAsker); ok {
		return a.ProbeInputCapacity(ctx, probeBytes)
	}
	return llm.InputCapacity{Source: llm.InputSourceNone}
}

// Submit forwards the dispatcher surface (2026-08-30, "dispatch the work") the way
// EmbedBatch forwards the batch one, and for the same reason: the index build now hands
// a file's chunks in and goes on to the next file, and it can only do that through a
// wrapper that offers Submit — a wrapper exposing only Embed and EmbedBatch would put the
// build back to one request at a time, silently, and every gate that indexes through this
// cache would measure that build instead of the shipped one.
//
// The hits are served from the cache and only the misses are handed in. A submission
// that is all hits is answered without the endpoint (llm.Resolved); a partial one is a
// handle over the inner handle that fills the gaps when it is resolved. Behind an inner
// embedder with no dispatcher the misses are embedded here, synchronously, and the handle
// returned is already resolved — the same fallback EmbedBatch makes.
func (e *CachingEmbedder) Submit(ctx context.Context, texts []string) llm.Pending {
	identity := e.id()
	dispatcher, canDispatch := e.inner.(llm.Dispatcher)
	if identity == "" {
		if canDispatch {
			return dispatcher.Submit(ctx, texts)
		}
		return llm.Resolved(e.EmbedBatch(ctx, texts))
	}
	out := make([]*vector.EvaluationVector, len(texts))
	var missIdx []int
	var missTexts []string
	for i, t := range texts {
		if v, ok := e.cache.get(vectorCacheKey(identity, t)); ok {
			out[i] = v
			e.cache.note(true)
			continue
		}
		e.cache.note(false)
		missIdx = append(missIdx, i)
		missTexts = append(missTexts, t)
	}
	if len(missTexts) == 0 {
		return llm.Resolved(out, nil)
	}
	if !canDispatch {
		vecs, err := e.embedMisses(ctx, missTexts)
		if err != nil {
			return llm.Resolved(nil, err)
		}
		for n, i := range missIdx {
			out[i] = vecs[n]
			e.cache.put(vectorCacheKey(identity, missTexts[n]), vecs[n])
		}
		return llm.Resolved(out, nil)
	}
	return &cachedPending{
		inner: dispatcher.Submit(ctx, missTexts), cache: e.cache, identity: identity,
		out: out, missIdx: missIdx, missTexts: missTexts,
	}
}

// embedMisses embeds the misses through the inner embedder's synchronous surface, in
// order — the batch one when it has it, one at a time when it does not.
func (e *CachingEmbedder) embedMisses(ctx context.Context, missTexts []string) ([]*vector.EvaluationVector, error) {
	if batcher, ok := e.inner.(llm.BatchEmbedder); ok {
		vecs, err := batcher.EmbedBatch(ctx, missTexts)
		if err != nil {
			return nil, err
		}
		if len(vecs) != len(missTexts) {
			return nil, errShortBatch
		}
		return vecs, nil
	}
	vecs := make([]*vector.EvaluationVector, 0, len(missTexts))
	for _, t := range missTexts {
		v, err := e.inner.Embed(ctx, t)
		if err != nil {
			return nil, err
		}
		vecs = append(vecs, v)
	}
	return vecs, nil
}

// cachedPending is a partially-cached submission: the misses are with the inner
// dispatcher, the hits are already in place, and resolving it joins the two and records
// the misses in the cache. Done and Started are the inner handle's — the outcome is in
// when the misses are, and what was sent is what the inner sent.
type cachedPending struct {
	inner     llm.Pending
	cache     *VectorCache
	identity  string
	out       []*vector.EvaluationVector
	missIdx   []int
	missTexts []string
}

func (p *cachedPending) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	vecs, err := p.inner.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	if len(vecs) != len(p.missTexts) {
		return nil, errShortBatch
	}
	out := append([]*vector.EvaluationVector(nil), p.out...)
	for n, i := range p.missIdx {
		out[i] = vecs[n]
		p.cache.put(vectorCacheKey(p.identity, p.missTexts[n]), vecs[n])
	}
	return out, nil
}

func (p *cachedPending) Done() <-chan struct{}    { return p.inner.Done() }
func (p *cachedPending) Started() <-chan struct{} { return p.inner.Started() }

var (
	errNoBatch    = embedError("wrapped embedder does not offer batch embedding")
	errShortBatch = embedError("wrapped embedder returned the wrong number of vectors")
)

type embedError string

func (e embedError) Error() string { return string(e) }
