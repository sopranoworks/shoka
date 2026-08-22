package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"sync"

	"github.com/sopranoworks/shoka/internal/storage/search"
)

// verdictsHeld bounds one corpus's memo, and the number is argued from what a corpus is
// ASKED rather than from what feels safe.
//
// A verdict can only ever be reached again by a REPEAT of its own question over its own
// passages, and a repeat comes from one reading trajectory: an ask_the_librarian run,
// which is at most maxBudgetRetries+1 = 3 attempts of at most maxSteps = 12 model
// round-trips (pkg/librarian), and at most one of those round-trips is a search. So
// thirty-six is every distinct question one trajectory can put to a corpus. An entry
// older than that belongs to a trajectory that has ended, and a trajectory that has
// ended will not ask again.
//
// What it costs when it is wrong is stated rather than hidden: a deployment that raises
// maxSteps, or two trajectories reading one project at once, fills it and the memo starts
// again. That costs an ask the memo would have saved, which is what the memo was saving.
// It is never correctness — every hit is keyed by the exact passages it was a verdict
// about.
//
// # Why it starts again rather than evicting one
//
// Within one trajectory the memo does not fill, so the reset lands BETWEEN trajectories,
// where the entries are already dead. Dropping the least useful single entry instead
// would need a recency order the memo does not keep, and inventing one — an LRU sized by
// guess — would be a second mechanism to be wrong about.
const verdictsHeld = 36

// verdictMemo is what a judge has already said, held by the corpus the passages are of.
//
// # What makes two lookups the same, and what makes a cached verdict still TRUE
//
// The query and the exact sequence of passages, in the order the judge would be shown
// them. That is the whole of what the judge is a function of — Rerank(ctx, query,
// passages) returns one score per passage in passage order and consults nothing else —
// so it is the whole of the key, and a hit returns what THAT call returned.
//
// This is also the answer to what happens when a document changes under the corpus, and
// it is why there is no invalidation entry point anywhere in this file. A corpus here is
// a git working tree that is written to while it is read; a document's text can change
// between two searches. When it does, the passage the retrieval hands the judge changes
// with it, so the key changes, so the old verdict is not reached — it is not stale, it is
// unreachable. Nothing has to notice the write. What the memo never does is attribute a
// verdict to text that was not scored.
//
// A verdict is not kept for a different SET either: one more document indexed between two
// asks, a narrower window, a different half's contribution, all produce a different
// sequence and therefore a different key. They have to — the verdict is over a set, and
// reusing it for a set of another shape would be scores attributed to documents nothing
// scored.
//
// # Only a verdict is kept
//
// A refusal is not. A judge that errored, or that scored the wrong number of passages,
// degraded THIS attempt; remembering that would turn one unreachable moment into an
// outage lasting as long as the corpus, which is the opposite of what a degrade means
// here.
//
// # Concurrency
//
// A corpus outlives a search, so more than one search will be inside this at once. The
// mutex is the whole of what protects it, it is held only around the map, and neither
// recall nor keep hands out its own storage: a hit is a copy, so a caller sorting or
// scaling what it was given cannot reach another caller's verdict.
type verdictMemo struct {
	mu sync.Mutex
	by map[string][]float64
}

// recall is what the judge said about exactly this query and these exact passages, if it
// has already said it of this corpus.
func (m *verdictMemo) recall(key string) ([]float64, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	got, ok := m.by[key]
	if !ok {
		return nil, false
	}
	out := make([]float64, len(got))
	copy(out, got)
	return out, true
}

// keep records a verdict, and starts the memo again when it is full. It copies for the
// same reason recall does.
func (m *verdictMemo) keep(key string, scores []float64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.by == nil || len(m.by) >= verdictsHeld {
		m.by = make(map[string][]float64, verdictsHeld)
	}
	held := make([]float64, len(scores))
	copy(held, scores)
	m.by[key] = held
}

// forget drops everything remembered.
//
// It is NOT an invalidation entry point for the cache and nothing reaches it as one: what
// makes a verdict true is in its key, so no write to a document, no rebuild of an index
// and no passage of time needs this. It exists for the ONE thing the key cannot carry —
// which judge answered. Installing a different judge (FSGitStorage.SetRerankJudge)
// installs a different function, and a verdict is a value of the function that gave it.
func (m *verdictMemo) forget() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.by = nil
	m.mu.Unlock()
}

// rememberedJudge is the deployment's judge with the corpus's memory in front of it.
//
// # It is not a stage
//
// It decides no order, promotes nothing and drops nothing. What it returns on a hit is
// exactly what the judge returned when it was asked, for exactly the query and passages it
// was asked about, so the ranking search.C.rerank computes is the judge's whether or not
// the judge was troubled for it. That is what lets the memo sit outside the path without
// anything outside the path touching an order.
//
// # It is invisible
//
// The path is handed a search.Judge and asks it; there is no branch in
// internal/storage/search that knows a memo exists, no field of RerankOutcome that counts
// one, and no way for a consumer to tell a hit from a call. search.RerankOutcome.Calls
// counts asks of THIS, which is the judge as far as the path is concerned, so it reads 1
// either way.
//
// # What a hit skips, and why that is right
//
// The shipped judge (librarian.HTTPCrossEncoder) holds a process-wide gate and re-reads
// its own scores afterwards, failing the call with ErrJudgeNotReproducible when the
// endpoint does not reproduce them. A hit skips all of that, because all of it already
// happened: what is remembered here is a verdict that PASSED that verification, and a
// refusal — including a non-reproducible one, which arrives as an error — is never
// remembered.
type rememberedJudge struct {
	j search.Judge
	m *verdictMemo
}

func (r rememberedJudge) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	key := verdictKey(query, passages)
	if scores, ok := r.m.recall(key); ok {
		return scores, nil
	}
	scores, err := r.j.Rerank(ctx, query, passages)
	if err != nil {
		// A refusal is this attempt's, not the corpus's. See verdictMemo.
		return nil, err
	}
	if len(scores) != len(passages) {
		// The judge's other refusal: a verdict that is not about this set. The path
		// degrades on it (search.C.rerank), and it is not remembered as a verdict
		// here for the same reason an error is not.
		return scores, nil
	}
	r.m.keep(key, scores)
	return scores, nil
}

// verdictKey is the query and the sequence of passages the judge would be shown, reduced
// to a digest.
//
// Length-prefixed, so no arrangement of passage boundaries can be spelled two ways: two
// different sets whose concatenations happen to coincide would otherwise share a key and
// one would be answered with the other's scores.
func verdictKey(query string, passages []string) string {
	h := sha256.New()
	var n [8]byte
	write := func(s string) {
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		io.WriteString(h, s)
	}
	write(query)
	for _, p := range passages {
		write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
