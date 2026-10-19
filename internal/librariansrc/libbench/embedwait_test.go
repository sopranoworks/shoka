package libbench

// What the whole-corpus embedding wait is derived from, and what it says when it ends.
//
// The defect these pin (2026-08-30, "the wait is derived"): waitEmbeddings took the
// document count and then waited a flat 180 seconds. A count that is passed in and ignored
// is not a derivation, and the constant it was ignored in favour of was a wall clock — 1.1
// seconds a document over the 157-document corpus, against a per-request ceiling of ninety.
//
// Every assertion here is about a RELATION between the wait and its parts, never about a
// duration: a test that pinned "the wait is N" would be the same defect written twice.

import (
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestTheWaitIsDerivedFromTheCountAndTheCeiling is the whole of §2 as a property. A
// constant — 180 seconds, or 245, or whatever a run took last — satisfies none of the
// three: it does not grow with the corpus, it does not grow with the ceiling, and it does
// not cover the requests it is supposed to be a budget for.
func TestTheWaitIsDerivedFromTheCountAndTheCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWaitIsDerivedFromTheCountAndTheCeiling")()
	const ceiling = 30 * time.Second

	// It covers what it is a budget for: one request per document, each priced at the
	// per-request ceiling. Anything less is a budget that expires while the endpoint is
	// still inside a request it is allowed to be inside.
	for _, docs := range []int{1, 2, 157, 1000} {
		if got, floor := embeddingWait(docs, ceiling), time.Duration(docs)*ceiling; got < floor {
			t.Errorf("embeddingWait(%d, %v) = %v; a budget for %d requests at %v is at least %v",
				docs, ceiling, got, docs, ceiling, floor)
		}
	}

	// It grows with the CORPUS. Twice the documents is twice the requests.
	half, whole := embeddingWait(100, ceiling), embeddingWait(200, ceiling)
	if want := whole - embeddingWaitPoll; (half-embeddingWaitPoll)*2 != want {
		t.Errorf("embeddingWait(200) - poll = %v; twice embeddingWait(100) - poll = %v — the wait does not scale with the count",
			want, (half-embeddingWaitPoll)*2)
	}

	// It grows with the CEILING. A deployment that allows a request twice as long allows
	// the build that is made of those requests twice as long.
	slow, fast := embeddingWait(50, 2*ceiling), embeddingWait(50, ceiling)
	if want := slow - embeddingWaitPoll; (fast-embeddingWaitPoll)*2 != want {
		t.Errorf("embeddingWait(50, %v) - poll = %v; twice embeddingWait(50, %v) - poll = %v — the wait does not scale with the ceiling",
			2*ceiling, want, ceiling, (fast-embeddingWaitPoll)*2)
	}
}

// TestAnUnstatedCeilingIsPricedAtTheServersDefault: a trial that configures no ceiling is
// not a trial with no budget. The price is the one the SERVER resolves an absent
// librarian.request_timeout to, read from where that default is declared — not a second
// number written here.
func TestAnUnstatedCeilingIsPricedAtTheServersDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnstatedCeilingIsPricedAtTheServersDefault")()
	for _, unstated := range []time.Duration{0, -time.Second} {
		if got, want := embeddingCeiling(unstated), livecfg.DefaultRequestTimeout; got != want {
			t.Errorf("embeddingCeiling(%v) = %v; want the server's own default %v", unstated, got, want)
		}
		if got, want := embeddingWait(7, unstated), embeddingWait(7, livecfg.DefaultRequestTimeout); got != want {
			t.Errorf("embeddingWait(7, %v) = %v; want %v", unstated, got, want)
		}
	}
	if got, want := embeddingCeiling(3*time.Second), 3*time.Second; got != want {
		t.Errorf("embeddingCeiling(%v) = %v; a stated ceiling is the stated one", want, got)
	}
}

// TestTheExpiredWaitNamesItsPartsAndTellsStuckFromSlow is §3. A wait that ends says how
// many of how many, how long it waited, what it derived the budget FROM, and which of the
// parts to look at — and it distinguishes a build that is slow from one that has stopped,
// which a flat timer cannot do at all.
func TestTheExpiredWaitNamesItsPartsAndTellsStuckFromSlow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheExpiredWaitNamesItsPartsAndTellsStuckFromSlow")()
	base := embedWaitOutcome{
		embedded: 119, target: 157, docs: 157,
		ceiling: 90 * time.Second, waited: 4 * time.Minute,
	}

	// The parts, on every outcome: the progress, the count, the ceiling, and the shape of
	// the derivation.
	for name, o := range map[string]embedWaitOutcome{
		"never moved":  withMove(base, 4*time.Minute, false),
		"stopped":      withMove(base, 3*time.Minute, true),
		"still moving": withMove(base, time.Second, true),
	} {
		msg := o.err().Error()
		for _, want := range []string{"119 of 157", "157 document(s) ×", "1m30s", "one request per document", "one request in flight", "Look at "} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: message does not name %q:\n%s", name, want, msg)
			}
		}
	}

	// A count that never moved, and one that stopped moving for longer than a single
	// request is permitted to take, are STUCK — and the message says the endpoint's speed
	// is not where to look.
	for _, o := range []embedWaitOutcome{withMove(base, 4*time.Minute, false), withMove(base, 3*time.Minute, true)} {
		if msg := o.err().Error(); !strings.Contains(msg, "STUCK") || strings.Contains(msg, "SLOW") {
			t.Errorf("a count that is not moving must read STUCK:\n%s", msg)
		}
	}

	// A count that was still moving when the budget ran out is SLOW: the endpoint is
	// answering, there was not enough budget for this corpus.
	if msg := withMove(base, time.Second, true).err().Error(); !strings.Contains(msg, "SLOW") || strings.Contains(msg, "STUCK") {
		t.Errorf("a count that is still moving must read SLOW:\n%s", msg)
	}
}

func withMove(o embedWaitOutcome, since time.Duration, moved bool) embedWaitOutcome {
	o.sinceMove, o.moved = since, moved
	return o
}
