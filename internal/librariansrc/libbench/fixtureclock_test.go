package libbench

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The fixture's document times must be determined (the 2026-08-21 "zero or one hundred"
// directive, § 1).
//
// A document's ordering key is the second its commit landed, and the librarian's
// same-day tie-break compares the same record — so which of two documents is "newer" was
// decided by where a second boundary fell while the corpus was being written. Two builds
// of the same case could disagree about it, which makes them two corpora.
//
// The bench installs a fixed clock now, so every document written without an intervening
// Sync shares one instant and the comparison between any two of them falls to the path,
// which is total. These tests pin that, and pin the one case that deliberately needs an
// instant of its own.
//
// No backend: Vector is off, so buildTrialEnv writes the corpus and stops.

func commitTimesOf(t *testing.T, caseName string) (map[string]time.Time, []string) {
	t.Helper()
	c, ok := Cases[caseName]
	require.Truef(t, ok, "unknown case %q", caseName)

	paths := buildOrder(t, caseName)
	env, err := buildTrialEnv(context.Background(), Config{}, c, StandIn{})
	require.NoError(t, err)
	t.Cleanup(env.close)

	times, err := env.s.LastCommitTimes(benchNS, benchProject, paths)
	require.NoError(t, err)
	require.Len(t, times, len(paths))
	return times, paths
}

// TestFixtureCommitTimesAreOneInstant: an ordinary case's documents all land together, so
// no pair of them can be ordered by the clock and the tie-break is the path.
func TestFixtureCommitTimesAreOneInstant(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixtureCommitTimesAreOneInstant")()
	// generated-recall is in the list deliberately, and it is the case that makes this test
	// capable of failing. A three-document corpus is written inside one second whatever clock
	// is in force, so it cannot tell a fixed clock from a real one; a corpus of a hundred and
	// fifty documents and more takes longer to write, so under the real clock its documents
	// span several seconds and this assertion is red.
	for _, name := range append(append([]string{}, hermeticCases...), "generated-recall") {
		times, paths := commitTimesOf(t, name)
		first := times[paths[0]]
		require.False(t, first.IsZero(), "%s: %s has no recorded commit time", name, paths[0])
		for _, p := range paths[1:] {
			require.Truef(t, times[p].Equal(first),
				"%s: %s landed at %s and %s at %s — the fixture's recency structure "+
					"depends on where a second boundary fell", name, paths[0], first, p, times[p])
		}
	}
}

// TestFixtureCommitOrderIsDetermined compares two independent builds of the same case.
// The absolute instant is the real now and moves between them; what must not move is the
// ORDER the instants impose, which is what reaches a ranking.
func TestFixtureCommitOrderIsDetermined(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixtureCommitOrderIsDetermined")()
	// rank renders each path's position in the newest-first order the times impose,
	// with ties (the ordinary case) collapsing to one rank.
	rank := func(times map[string]time.Time, paths []string) []string {
		base := times[paths[0]]
		out := make([]string, 0, len(paths))
		for _, p := range paths {
			out = append(out, p+"@"+times[p].Sub(base).String())
		}
		return out
	}
	for _, name := range append(append([]string{}, hermeticCases...), "temporal-same-day") {
		a, pa := commitTimesOf(t, name)
		b, pb := commitTimesOf(t, name)
		require.Equal(t, pa, pb, "%s: the two builds wrote different paths", name)
		require.Equalf(t, rank(a, pa), rank(b, pb),
			"%s: two builds of the same case ordered its documents differently in time", name)
	}
}

// TestTemporalSameDayCorrectiveIsStrictlyLater pins the one case that needs an instant of
// its own: the stale and corrective documents share a filename date, so only the commit
// time can separate them, and the case asks for the separation by calling Sync.
func TestTemporalSameDayCorrectiveIsStrictlyLater(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalSameDayCorrectiveIsStrictlyLater")()
	times, _ := commitTimesOf(t, "temporal-same-day")
	stale, corrective := times[sameDayStalePath], times[sameDayCorrectivePath]
	require.False(t, stale.IsZero())
	require.False(t, corrective.IsZero())
	require.Truef(t, corrective.After(stale),
		"the corrective (%s) must land strictly after the stale document (%s)", corrective, stale)
	require.GreaterOrEqual(t, corrective.Unix()-stale.Unix(), int64(1),
		"a sub-second gap is lost to the second-resolution ordering key")
}
