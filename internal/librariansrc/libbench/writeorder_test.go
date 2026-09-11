package libbench

import (
	"context"
	"sort"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The corpus a case writes must be written in the SAME ORDER every time (the
// 2026-08-21 "zero or one hundred" directive, § 1).
//
// This is not a style rule. A document's ordering key is the second its commit landed,
// so the sequence a corpus is written in decides which of its documents are newer than
// which; that reaches the librarian as the same-day recency tie-break and as the order
// the term postings are walked. Every case that held its documents in a map used to
// write them by ranging over it, and Go randomises a map range per loop — so the
// fixture's recency structure was drawn fresh on every build, and two runs of the same
// gate were not measuring the same corpus.
//
// It needs no backend, no network and no store: a recording writer and the case's own
// Build, called twice. Go's randomisation means a reintroduced `for path := range m`
// fails this within a handful of iterations, in one process, every time.

// orderWriter records the sequence of paths a Build writes and nothing else.
type orderWriter struct{ paths []string }

func (o *orderWriter) Write(path, _ string) error { o.paths = append(o.paths, path); return nil }
func (o *orderWriter) Count() int                 { return len(o.paths) }

func buildOrder(t *testing.T, name string) []string {
	t.Helper()
	c, ok := Cases[name]
	require.Truef(t, ok, "unknown case %q", name)
	w := &orderWriter{}
	require.NoError(t, c.Build(context.Background(), w))
	return w.paths
}

// hermeticCases are the registered cases whose Build touches neither the network nor a
// dataset cache. The downloaded ones are covered by TestWriteAllIsPathOrdered below,
// which pins the one helper all of them write through.
var hermeticCases = []string{"smoke", "harmony-exercise", "synthesis-6doc"}

func TestCaseBuildOrderIsDetermined(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCaseBuildOrderIsDetermined")()
	const rounds = 8
	for _, name := range hermeticCases {
		first := buildOrder(t, name)
		require.NotEmpty(t, first, "%s wrote nothing", name)
		for i := 2; i <= rounds; i++ {
			require.Equalf(t, first, buildOrder(t, name),
				"%s: build %d wrote its corpus in a different order than build 1 — "+
					"the fixture's recency structure is being drawn fresh per run", name, i)
		}
	}
}

// TestWriteAllIsPathOrdered pins the helper itself, which is what the downloaded cases
// write their planted documents through. A map big enough that Go's randomisation
// cannot coincide with path order by luck.
func TestWriteAllIsPathOrdered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWriteAllIsPathOrdered")()
	files := map[string]string{}
	var want []string
	for _, p := range []string{
		"z/last.md", "a/first.md", "m/middle.md", "b/second.md", "y/near-last.md",
		"c/third.md", "x/far.md", "d/fourth.md", "w/other.md", "e/fifth.md",
	} {
		files[p] = "body of " + p
		want = append(want, p)
	}
	sort.Strings(want)
	for i := 0; i < 8; i++ {
		w := &orderWriter{}
		require.NoError(t, writeAll(w, files))
		require.Equal(t, want, w.paths)
	}
}

// TestCaseNamesAreSorted pins the registry listing, which is walked out of a map and
// reaches a help screen and a report.
func TestCaseNamesAreSorted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCaseNamesAreSorted")()
	for i := 0; i < 8; i++ {
		got := CaseNames()
		want := append([]string(nil), got...)
		sort.Strings(want)
		require.Equal(t, want, got)
	}
}
