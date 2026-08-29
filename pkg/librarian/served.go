package librarian

import (
	"fmt"
	"sort"
	"sync"
)

// One passage, one admission (2026-08-07).
//
// # The failure this exists to stop
//
// Asked "What format does a rohrpost Order ID have, and does the minter handle
// collisions?" against a 4096-token window, the librarian did not answer. It returned
// the Layer-3 refusal — "21 documents were relevant, and even after summarising them
// the material exceeds the model's context window" — and the three distinct outcomes a
// twelve-trial capture recorded were not three answers but the SAME refusal with three
// different counts: 18, 21 and 24.
//
// The counts are the tell. The corpus surfaced eight distinct documents. The transcript
// held eighteen to twenty-four BODIES because the model kept re-searching near
// paraphrases of its own query — "rohrpost Order ID format", "rohrpost Order ID",
// "Order-ID", "Order-ID mint" — and every one of those searches auto-read the same top
// three documents AGAIN, at up to 1500 characters each. The budget was spent on
// duplicates, the reduce ladder ran twice on material that was already redundant, and
// then Layer 3 refused a question whose answer had been auto-read by the FIRST search:
// directives/2026-07-22-unify-order-id-minting.md, in the very first tool result.
//
// The wasted admissions are also where the run-to-run difference lived. Which paraphrase
// the model happened to pick decided how many duplicate bodies piled up, so the refusal's
// document count — and therefore the answer text — was a function of the route rather
// than of the corpus. Removing the duplicates removes both problems at once: the budget
// is spent on distinct material, and what the model holds becomes the SET of documents
// retrieval reached rather than the sequence of queries that reached them.
//
// # Why the transcript is the right place to enforce it
//
// Re-reading is not a model defect to be prompted away — a document already in the
// context genuinely IS the answer to "read it again", and the model has no way to know
// what a tool call will return before making it. Shoka knows. It has already served the
// bytes, they are still in the conversation it is about to resend, and sending them a
// second time buys nothing at any window size. The marker left in their place says so
// explicitly, so the model can see the document is available rather than infer that the
// read failed.
//
// # Scope
//
// Per attempt, like searchExhaustion and for the same reason: a budget retry re-runs the
// loop from an empty transcript, so nothing has been served yet and the memo must start
// empty too. A nil *servedMemo is valid and inert at every call site — that is the
// fail-open path, and with it the tools behave exactly as they did before this existed.
//
// # What it is now, and what it stopped being (2026-08-26)
//
// It used to hold its own record of what had been served: a set of (path, hash-of-bytes)
// keys, a set of paths, and a set of paths retrieval had returned. Every one of those is a
// fact about where an answer came from, and provenance.go is where that fact lives now, so
// this type holds the PROVENANCE and its own four counters and nothing else. The hash went
// with the duplication: it existed to answer "have these bytes been served" without keeping
// the bytes, and the object keeps them.
type servedMemo struct {
	mu sync.Mutex

	// prov is where the answer came from — the documents served, what each served, and
	// every path retrieval returned. It outlives this memo: Ask hands it to the Result.
	prov *Provenance

	searches   int // searches observed
	barren     int // consecutive searches that surfaced nothing new
	redundant  int // admissions suppressed
	suppressed int // characters not sent because of those suppressions
}

func newServedMemo() *servedMemo { return &servedMemo{prov: NewProvenance()} }

// provenance is the object this memo built. Nil-safe, like everything here.
func (m *servedMemo) provenance() *Provenance {
	if m == nil {
		return nil
	}
	return m.prov
}

// admit records an intent to put this passage in front of the model and reports
// whether it is the FIRST time. A false return means the transcript already holds
// these bytes and the caller should send a marker instead.
//
// The decision is the object's — it holds what was served, so it can compare — and what is
// kept here is the count and the size, which are facts about the SAVING and not about the
// answer's sources.
func (m *servedMemo) admit(path string, content []byte) bool {
	if m == nil {
		return true
	}
	if m.prov.Admit(path, string(content)) {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.redundant++
	m.suppressed += len(content)
	return false
}

// noteRead records what an EXPLICIT read put in front of the model, and counts nothing.
//
// # Why it is not admit
//
// `admit` answers "is this the first time", and its false branch increments `redundant`
// and adds the body's length to `suppressed` — two counters that exist to measure what the
// transcript was SPARED (see loop.go's loopTrace: "a count far above DistinctDocs means the
// budget went on duplicates"). The explicit-read path spares nothing: `tools.go`'s
// readDispatch serves the bytes in full every time the model asks, deliberately and for a
// measured reason, and it called `admit` and discarded the answer. So a re-read the model
// asked for was counted as an admission suppressed and its characters as characters not
// re-sent, when they were sent — through `Result.Trace.RedundantAdmissions` and
// `SuppressedChars`, and through the converged log line's `suppressed_readmissions`
// (2026-08-28, `d9c3c88` §7.2).
//
// The record itself is still kept, and that is the whole reason this path touches the memo
// at all: a later AUTO-read of the same document must know the transcript already holds it.
// What changes is only that a saving which did not happen is no longer counted as one.
func (m *servedMemo) noteRead(path string, content []byte) {
	if m == nil {
		return
	}
	m.prov.Admit(path, string(content))
}

// held reports whether any body of this document is already in the transcript.
func (m *servedMemo) held(path string) bool { return m.provenance().Holds(path) }

// suppress records that an admission was skipped because held() was already true. It
// exists so the auto-read path — which decides BEFORE reading, and therefore never
// learns the size it avoided — still contributes to the redundancy count.
// heldPaths is every path some body of which is already in the transcript.
//
// It is the same fact `held` answers, as data rather than as a question, because that is
// what crosses the boundary: the recency place is chosen inside the search derivation now
// (internal/storage/search.C.reading), and a question's field is a value — a predicate
// handed across would let this memo change under a derivation that had already begun.
//
// Sorted, because what crosses is a request's field and the object's order is the order the
// loop happened to serve in — a value that differs run to run for no reason is a value a
// derivation can differ on.
func (m *servedMemo) heldPaths() []string {
	out := m.provenance().Paths()
	sort.Strings(out)
	return out
}

func (m *servedMemo) suppress() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.redundant++
}

// noteSearch records one search's ranked result set and returns how many of its paths
// retrieval had never surfaced before.
//
// A search is BARREN when that count is zero AND the search returned something: every
// document it found was already known. That is a statement about retrieval, not about the
// model's wording — two different paraphrases that reach the same ten documents are the
// same search as far as the transcript is concerned.
//
// A search that returned NOTHING is excluded, for the reason searchExhaustion.observe
// excludes it too: an empty result set says the corpus has no match, which is a different
// condition with a different and better outcome (the not-found answer, naming what was
// searched for). Reading it as convergence would answer "here is what I found" over a
// transcript holding nothing found, and would reach that conclusion FASTER than the
// not-found rule it would pre-empt.
func (m *servedMemo) noteSearch(paths []string) int {
	if m == nil {
		return 0
	}
	novel := m.prov.Surface(paths)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.searches++
	switch {
	case len(paths) == 0:
		// Says nothing about convergence. It must not extend a run — and it must not
		// break one either, for the same reason an unmeasurable coverage observation
		// does not: the searches on each side of it stay adjacent.
	case novel == 0:
		m.barren++
	default:
		m.barren = 0
	}
	return novel
}

// barrenRun is how many consecutive barren searches mean retrieval has converged.
//
// One, and the strictness of "barren" is what makes one enough. A barren search is not
// one whose top hit repeated, nor one that added little — it is one in which EVERY path
// of a ten-result set had already been surfaced in this same attempt. Retrieval that
// returns a set it has already returned in full will keep doing so; the measured routes
// show it does, three and four times over.
//
// The condition is deliberately not "the model repeated a query". The two captured
// routes repeated DIFFERENT queries at different points, and one of them reached its
// barren search through a phrasing it had never used before.
const barrenRun = 1

// minSearchesBeforeConverged keeps the very first search from ever being read as
// convergence. A single search has nothing to be redundant with, so this can only
// matter if a corpus returns an empty set — and "found nothing" is searchExhaustion's
// question, not this one.
const minSearchesBeforeConverged = 2

// converged reports that further searching cannot add material: retrieval has returned
// only already-surfaced documents for barrenRun consecutive searches.
//
// It says nothing about whether the answer is present — that is what the documents
// themselves say. It says the loop has everything the corpus is going to give it, which
// is the moment to synthesise rather than to spend another round-trip re-asking.
func (m *servedMemo) converged() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.searches >= minSearchesBeforeConverged && m.barren >= barrenRun
}

// stat returns the counters for the trace and the log line. `distinct` is the object's —
// it is the number of documents the answer drew on, and asking anything else for it would
// be a second count of the same thing.
func (m *servedMemo) stat() (distinct, searches, redundant, suppressed int) {
	if m == nil {
		return 0, 0, 0, 0
	}
	n := m.prov.count()
	m.mu.Lock()
	defer m.mu.Unlock()
	return n, m.searches, m.redundant, m.suppressed
}

// alreadyServedMarker stands in for a body the transcript already holds.
//
// It names the path and keeps the same "=== path ===" framing the real admission uses,
// so the model reads it as the document it asked for rather than as a failure. Saying
// where the content is matters: an unexplained empty result invites exactly the retry
// this is trying to stop.
func alreadyServedMarker(path, meta string) string {
	return fmt.Sprintf("=== %s%s ===\n(already provided in full earlier in this conversation)", path, meta)
}
