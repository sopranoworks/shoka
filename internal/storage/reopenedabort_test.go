package storage

// TestVector_AReopenedProjectWithFourFailingDocumentsNamesAllFour is open.md item BM's own
// closing line, re-tested against the mechanism as it stands today. The consecutive-failure
// abort BM originally measured (vectorSweepConsecFailLimit = 3, aborting a re-opened pass at
// its third failure and leaving the rest unlogged) is gone entirely — replaced, across two
// later directives, by the endpoint-stopped-serving condition (item BM's own "MOST OF IT IS
// BUILT" note) and by item DP's per-pass log of what a standing verdict skips. BM's own
// "Proved closed by" line — "a re-opened project with more than three failing documents
// whose log names all of them" — was left unmet because a re-opened pass named NONE of them
// (each was only named on the pass that first attempted it). DP's fix is exactly what closes
// that gap: proved here directly, at BM's own scale.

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
	// recorded. This is the build BM's own text says already logs all of them.
	unindexed, neverReached := pass(t, s)
	require.Equal(t, len(failing), unindexed)
	require.Zero(t, neverReached, "the endpoint answered every request; nothing was ever reached-not")

	// The "re-open": a second pass over the same, unchanged project. This is the pass BM's
	// own gap is about — the one where every one of the four should be named and, before
	// DP, none was.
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
