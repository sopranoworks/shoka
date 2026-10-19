package libconfig

// TestRetireClassifierRunsBeforeTheNewProbe is open.md item CJ: installClassifier retires
// the OLD embedder (failing its queued-but-undispatched work) BEFORE pointing the store at
// the new one — o.retireClassifier(emb), then o.store.SetVectorConfig(...), which is what
// SetVectorConfig's own probe (deriveInputBound -> ProbeInputCapacity) runs inside. That
// order is the whole of what keeps a reload's probe from queueing behind whatever a
// running sweep had backed up on the retired door: retiring first fails the queued
// backlog outright (llm.TestPool_ARetiredClientsQueuedWorkFailsAndItsReplacementIsSent
// pins the pool's OWN side of that), so the probe that follows meets an empty queue.
//
// The pool-level mechanism was pinned; that installClassifier actually CALLS retire
// before the probe was asserted only by reading the source in review, with nothing here
// that would fail if the two lines swapped back — this is that pin, read the same way
// TestNoTimerRemainsInThePool (pkg/librarian/llm) already reads pool.go for a property of
// the SOURCE rather than a property a timing race could assert flakily: the line that
// calls SetVectorConfig has to depend on retireClassifier already having been called,
// through Go's own evaluation order, or a caller's every reload risks racing the two.

import (
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestRetireClassifierRunsBeforeTheNewProbe(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRetireClassifierRunsBeforeTheNewProbe")()
	src, err := os.ReadFile("owner.go")
	if err != nil {
		t.Fatal(err)
	}
	body := functionBody(t, string(src), "func (o *Owner) installClassifier(")

	// The exact calls of the SUCCESS path — installClassifier also calls both of these
	// with nil in its two early-return branches (classifier disabled; embedder would not
	// build), in the OTHER order, which is correct there (there is no new embedder to
	// probe) and irrelevant to this item. Matching the literal argument is what tells
	// the success-path pair from those two.
	const retireCall = "o.retireClassifier(emb)"
	const probeCall = "o.store.SetVectorConfig(&storage.VectorIndexConfig{"
	retireAt := strings.Index(body, retireCall)
	probeAt := strings.Index(body, probeCall)
	if retireAt < 0 {
		t.Fatalf("installClassifier no longer calls %q — this pin has nothing to check the order of", retireCall)
	}
	if probeAt < 0 {
		t.Fatalf("installClassifier no longer calls %q — this pin has nothing to check the order of", probeCall)
	}
	if retireAt >= probeAt {
		t.Fatalf("o.retireClassifier is called AFTER o.store.SetVectorConfig in installClassifier "+
			"(retire at byte %d, SetVectorConfig at byte %d of the function body): the new embedder's "+
			"input-bound probe would queue behind whatever the retired embedder's door still had queued, "+
			"instead of meeting an already-failed, empty queue", retireAt, probeAt)
	}
}

// functionBody extracts one top-level function's braced body from Go source, by its
// signature prefix, for a source-shape pin like this one — the same kind of narrow,
// deliberate file read TestNoTimerRemainsInThePool (pkg/librarian/llm) uses on pool.go.
func functionBody(t *testing.T, src, signaturePrefix string) string {
	t.Helper()
	start := strings.Index(src, signaturePrefix)
	if start < 0 {
		t.Fatalf("signature %q not found in source", signaturePrefix)
	}
	openBrace := strings.Index(src[start:], "{")
	if openBrace < 0 {
		t.Fatalf("no opening brace found after signature %q", signaturePrefix)
	}
	rest := src[start+openBrace:]
	depth := 0
	for i, r := range rest {
		switch r {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[:i]
			}
		}
	}
	t.Fatalf("unbalanced braces reading the function body starting at signature %q", signaturePrefix)
	return ""
}
