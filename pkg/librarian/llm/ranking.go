package llm

import "context"

// The rerank role's door onto the pool (pool.go). The client that uses it lives in
// pkg/librarian (HTTPCrossEncoder), which cannot reach an unexported pool, so this is the
// one role whose door is an exported type: what it exports is submit-and-resolve (Rank)
// and retire (Close), and nothing of the pool.
//
// # What a ranking is, and why it is the unit
//
// A ranking is N one-pair requests and one verification re-read, issued in order by ONE
// worker. It is one job, not N: with the pair as the unit two rankings' pairs would
// interleave on the slots, and the re-read would be separated from the reading it
// verifies — which is the condition the re-read exists to detect. It is not one request
// either: the endpoint was measured scoring a pair as a function of its position inside a
// batch request, twice and in ten fresh processes, while a pair sent alone is bit-stable
// (progress/2026-09-07-rerank-is-one-request.md §2.2). The one-pair form is the fix and
// the job is what keeps a ranking together.
//
// Until 2026-09-07 this was `rerankGate` in pkg/librarian/crossencoder.go: a process-wide
// one-place channel held for the whole ranking — a semaphore over shared state, a second
// mechanism beside the queue, with a constant bound. It is deleted; the rerank pool at its
// default is the same guarantee with the pool's properties, and no lock replaces it.

// DefaultRerankInFlight is how many rankings this process has at the rerank endpoint at
// once when the configuration does not say. The setting is `librarian.rerank_in_flight`
// (internal/config), read by the configuration owner (internal/libconfig) where the judge
// is installed; an absent, zero or negative value resolves to this.
//
// One, argued from what a cross-encoder endpoint is on the family measured: a server that
// fills one decode from every slot that is processing. Two of this process's requests in
// flight are two sequences in one ubatch, and each score is then a function of the
// other's presence — four rankings issued at once gave four distinct score vectors, none
// of them the quiet one, and the same four serialised gave one (2026-08-11). The
// embedding argument's "never idle" clause does not apply: a job issues its N+1 requests
// back to back on one worker, so the endpoint is never waiting on this process between
// pairs beyond one round trip. The chat argument's "a second client beside a running
// call" applies with the sign reversed: a second ranking beside a running one adds no
// throughput on this family (the server walks pairs serially) and does move scores.
//
// Above one is a claim that the endpoint isolates slots, which this package has no basis
// for and the operator may have. An operator who raises it is told, in the key's
// documentation, that the verification re-read is what will tell them if they were wrong,
// and that a refusal costs a search its ranking and not its results.
const DefaultRerankInFlight = 1

// rankingPool is the rerank role's pool: one per process, as wide as the last judge
// asked for.
var rankingPool = newPool("ranking", DefaultRerankInFlight)

// RankingDoor is what a cross-encoder client holds to have its rankings issued through
// the rerank pool. One per client; a door is a value, and a client that is never closed
// leaks nothing.
type RankingDoor struct {
	d *door
}

// NewRankingDoor opens a door onto the rerank pool, first handing the pool the count the
// caller was configured with (a value below one is DefaultRerankInFlight). The count is
// the pool's — a second client built with another count changes it for every client —
// because the bound is a property of the endpoint and not of a client.
func NewRankingDoor(inFlight int) *RankingDoor {
	if inFlight < 1 {
		inFlight = DefaultRerankInFlight
	}
	rankingPool.setConsumers(inFlight)
	return &RankingDoor{d: rankingPool.door()}
}

// Rank submits fn — the whole ranking: every pair and the re-read — as one job and waits
// for its scores. A caller whose context ends while the ranking is queued gets the
// pool's error and nothing is sent; one whose context ends mid-ranking gets the pair
// that was in flight aborted and the rest never issued.
func (r *RankingDoor) Rank(ctx context.Context, fn func(context.Context) ([]float64, error)) ([]float64, error) {
	return submit(r.d, ctx, fn).Resolve(ctx)
}

// Close retires the door: a ranking still queued through it fails without being sent,
// nothing more is accepted through it, and one in flight finishes.
func (r *RankingDoor) Close() error {
	r.d.close()
	return nil
}
