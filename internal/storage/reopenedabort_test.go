package storage

// TestVector_AReopenedProjectWithFourFailingDocumentsNamesAllFour checks that a re-opened
// project with more than three failing documents logs the name of every one. A
// consecutive-failure abort once stopped a re-opened pass at its third failure
// (vectorSweepConsecFailLimit = 3) and left the rest unlogged; that abort is gone entirely,
// replaced by the endpoint-stopped-serving condition and by a per-pass log of what a standing
// verdict skips. Before that log, a re-opened pass named NONE of the failing documents (each
// was only named on the pass that first attempted it). The per-pass log closes that gap, and
// this test proves it directly, at that scale.

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// doorFilename is doorDocs' own naming rule (sweep_asks_the_door_test.go), named here so a
// path can be asserted on without guessing it back out of a marker.
func doorFilename(i int) string { return fmt.Sprintf("doc%02d.md", i) }

func TestVector_AReopenedProjectWithFourFailingDocumentsNamesAllFour(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_AReopenedProjectWithFourFailingDocumentsNamesAllFour")()
	files := doorDocs(7)
	e := newStandInEndpoint(4)
	failing := []int{1, 3, 4, 6} // four of seven, MORE than the old abort's three
	for i := range 7 {
		e.track(doorMarker(i))
	}
	e.answers("verdict", doorMarker(failing[0]), doorMarker(failing[1]), doorMarker(failing[2]), doorMarker(failing[3]))
	s := doorStore(t, e, files)

	// The "first build": every one of the four is attempted and refused, its verdict
	// recorded.
	unindexed, neverReached := pass(t, s)
	require.Equal(t, len(failing), unindexed)
	require.Zero(t, neverReached, "the endpoint answered every request; nothing was ever reached-not")

	// The "re-open": a second pass over the same, unchanged project. Every one of the
	// four should be named in this pass.
	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	for _, i := range failing {
		path := doorFilename(i)
		assert.Contains(t, logs.String(), path,
			"the re-opened pass must name %s, one of the four failing documents: %s", path, logs.String())
	}
	assert.Zero(t, s.VectorSweepAborts(),
		"nothing here should abort: the endpoint answered every request, it just refused four of them")
}
