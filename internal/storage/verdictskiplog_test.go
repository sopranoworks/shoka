package storage

// TestVector_APassNamesTheDocumentsItSkipsOnAStandingVerdict is open.md item DP: a document
// the endpoint gave a verdict on is not handed in again while its content stands
// (verdictStands), so it produces no "vector sweep embed failed" line on any pass after the
// one that first attempted it. An operator reading only the passes after that one sees
// `unindexed: N` and no line anywhere naming which N.
//
// Proved here: a second pass over a project whose one document already carries a standing
// verdict logs, once, at Debug (a level below a failure — this is not a failure, it is the
// record the skip itself removed), the path it skipped.

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestVector_APassNamesTheDocumentsItSkipsOnAStandingVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_APassNamesTheDocumentsItSkipsOnAStandingVerdict")()
	files := doorDocs(4)
	e := newStandInEndpoint(4)
	for i := range 4 {
		e.track(doorMarker(i))
	}
	e.answers("verdict", doorMarker(2))
	s := doorStore(t, e, files)

	// Pass 1: doc02 is refused and its verdict recorded.
	unindexed, _ := pass(t, s)
	require.Equal(t, 1, unindexed, "the fixture did not leave exactly one document out of the index")

	// Now capture logs at Debug for pass 2, where the skip actually happens.
	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	assert.Contains(t, logs.String(), "vector sweep: skipped on the endpoint's standing verdict",
		"the pass that skips on a standing verdict must say so somewhere: %s", logs.String())
	assert.Contains(t, logs.String(), "doc02.md",
		"the skip line must name the document it skipped, not just that something was skipped: %s", logs.String())
}
