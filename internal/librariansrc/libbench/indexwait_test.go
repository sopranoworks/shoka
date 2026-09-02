package libbench

// The index wait asks the STORE, and sends nothing (2026-08-30, "the wait asks the store").
//
// The defect these pin: waitVectorReady here and waitIndexed in genrunner.go both polled
// SearchFilesHybrid every 200 ms until it stopped reporting Degraded, and that door runs the
// semantic derivation — it embeds the query. So the readiness wait fired five embedding
// requests a second into the endpoint the build had just finished saturating, for up to two
// minutes, after every corpus build of every gate. And waitIndexed's first loop counted a
// FAILED embedding as a finished one, which is the condition waitEmbeddings was changed
// away from: it lets a corpus reach the ranking with documents that carry no vector.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// countingEmbedder counts every request that reaches an embedding endpoint, and can refuse
// them all. It is deliberately NOT a dispatcher and NOT a batch embedder: one call here is
// one request there, which is what makes "the wait sent nothing" a countable claim.
type countingEmbedder struct {
	HashEmbedder
	calls atomic.Int64
	// refuse, when non-empty, is the marker whose texts the endpoint refuses. One
	// document's worth, deliberately: the sweep's circuit breaker aborts the whole pass
	// after vectorSweepConsecFailLimit consecutive failures, and an aborted sweep is a
	// different fault from the one under test. A corpus SHORT ONE VECTOR is the shape the
	// old condition let through.
	refuse string
}

func (c *countingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	c.calls.Add(1)
	if c.refuse != "" && strings.Contains(text, c.refuse) {
		return nil, fmt.Errorf("the endpoint refused this text")
	}
	return c.HashEmbedder.Embed(ctx, text)
}

// indexWaitStore writes `docs` documents into a fresh store, installs `e` as the embedding
// backend and starts the vector worker. It returns the store and the project it wrote.
func indexWaitStore(t *testing.T, ctx context.Context, e *countingEmbedder, docs int) (*storage.FSGitStorage, string, string) {
	t.Helper()
	return indexWaitStoreWith(t, ctx, e, docs, nil)
}

// indexWaitStoreWith is indexWaitStore with `mark` naming documents that carry an extra
// word, so an embedder can refuse exactly those.
func indexWaitStoreWith(t *testing.T, ctx context.Context, e *countingEmbedder, docs int, mark map[int]string) (*storage.FSGitStorage, string, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	const ns, proj = "wait", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for i := range docs {
		_, werr := s.WriteFileVersioned(ns, proj, fmt.Sprintf("doc%02d.md", i),
			fmt.Sprintf("# document %d\n\n%s the word this document holds is number %d.\n", i, mark[i], i), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(60_000_000_000), "WAL drain")
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: HashEmbedderModel})
	s.StartVectorWorker(ctx, 0)
	return s, ns, proj
}

// settle is the join this package can make, and it is here because it is needed rather
// than tidy. The vector worker writes into the project repository, and t.TempDir()'s
// RemoveAll runs after this test's cleanups — so a worker still mid-write leaves
// "directory not empty", which is what -race -count=30 caught twice in thirty on
// 2026-08-30. The store's own join, vecWorkerWG, is unexported and Close deliberately does
// NOT await the worker (see its field doc: "the test owns the cancel+join"), so a test in
// THIS package cannot join the goroutine at all.
//
// Waiting for each project's readiness is equivalent for the purpose: the flag is set at
// the END of that project's reconcile, after its last write and after the prune, so
// nothing further is written into the directory that is about to be removed.
func settle(t *testing.T, ctx context.Context, s *storage.FSGitStorage, ns string, projects ...string) {
	t.Helper()
	for _, p := range projects {
		_, werr := s.WaitVectorReady(ctx, ns, p)
		require.NoError(t, werr, "settling %s/%s", ns, p)
	}
}

// TestTheIndexWaitAsksTheStoreAndSendsNothing is the pin. Once the index is built, the wait
// answers again with ZERO requests to the embedding backend — because it reads the store's
// own readiness flag. Put a search back in it and the count moves, because the door embeds
// the query.
func TestTheIndexWaitAsksTheStoreAndSendsNothing(t *testing.T) {
	ctx := context.Background()
	e := &countingEmbedder{}
	s, ns, proj := indexWaitStore(t, ctx, e, 4)

	require.NoError(t, waitIndexBuilt(ctx, s, ns, proj, 4, 0, 0))
	built := e.calls.Load()
	require.Positive(t, built, "the BUILD embeds; if it did not, this test is not measuring what it thinks")

	// The wait, again, over an index that is already built. Everything it needs is in the
	// store, so nothing may leave for the endpoint.
	require.NoError(t, waitIndexBuilt(ctx, s, ns, proj, 4, 0, 0))
	require.Equal(t, built, e.calls.Load(),
		"the readiness wait sent %d request(s) to the embedding endpoint; it must send none",
		e.calls.Load()-built)

	settle(t, ctx, s, ns, proj)
}

// TestTheIndexWaitFailsWhenADocumentDidNotEmbed is §3. ONE refused document out of four —
// too few in a row for the sweep's breaker, so the sweep finishes and marks the project
// ready, and every other signal says the index is built. The wait must still fail, naming
// how many of how many, rather than handing the ranking a corpus that is short a vector.
//
// This is exactly what `embedded+failed >= docs` let through in the generated-corpus
// runner: the failed document counted as a finished one.
func TestTheIndexWaitFailsWhenADocumentDidNotEmbed(t *testing.T) {
	ctx := context.Background()
	e := &countingEmbedder{refuse: "REFUSEME"}
	s, ns, proj := indexWaitStoreWith(t, ctx, e, 4, map[int]string{2: "REFUSEME"})

	err := waitIndexBuilt(ctx, s, ns, proj, 4, 0, 0)
	require.Error(t, err, "a document was refused and the wait reported success")
	require.Contains(t, err.Error(), "failed to embed")
	require.Contains(t, err.Error(), "1 of 4 document(s)")

	// The wait returns at the FIRST failure it sees, so the sweep is still working.
	settle(t, ctx, s, ns, proj)
}

// TestTheWaitReadsItsOwnProjectsFlagAndNotTheSweepCount pins WHICH signal the wait reads.
//
// Two signals could plausibly answer "is this corpus indexed": the project's own readiness
// flag, set at the end of reconcileProjectVectors, and vecSweepsDone, which counts passes
// over EVERY project. The second is the wrong one and this is why: here the second project's
// embedder is blocked, so the sweep never completes, and a wait resting on the sweep count
// would never return even though the corpus it was asked about has been indexed since the
// first project finished.
//
// There is no clock in this test: if the wait does not return, the receive below does not
// return, and the run fails on its own -timeout.
func TestTheWaitReadsItsOwnProjectsFlagAndNotTheSweepCount(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	const ns, first, second = "wait", "aaa", "zzz"
	require.NoError(t, s.CreateProject(ns, first))
	require.NoError(t, s.CreateProject(ns, second))
	_, err = s.WriteFileVersioned(ns, first, "one.md", "# first\n\nthe first project's only document.\n", "")
	require.NoError(t, err)
	_, err = s.WriteFileVersioned(ns, second, "one.md", "# second\n\nHOLDHERE the second project's only document.\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(60_000_000_000), "WAL drain")

	release := make(chan struct{})
	var released atomic.Bool
	t.Cleanup(func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
		_ = s.Close()
	})

	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: blockingEmbedder{on: "HOLDHERE", release: release},
		Model:    HashEmbedderModel,
	})
	// os.ReadDir sorts, and discoverProjects walks it in that order, so "aaa" is swept
	// before "zzz" — which is what makes this deterministic rather than a coin toss.
	require.Less(t, first, second)
	entries, rerr := os.ReadDir(filepath.Join(dir, ns))
	require.NoError(t, rerr)
	var projects []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), "@") && !strings.HasPrefix(e.Name(), ".") {
			projects = append(projects, e.Name())
		}
	}
	require.Equal(t, []string{first, second}, projects, "the sweep walks the directory in this order")

	s.StartVectorWorker(ctx, 0)

	done := make(chan error, 1)
	go func() { _, werr := s.WaitVectorReady(ctx, ns, first); done <- werr }()
	require.NoError(t, <-done, "the wait on %q did not return while %q was still blocked", first, second)

	// And the second project is demonstrably still unfinished, so what answered the wait
	// was the first project's own readiness and not the end of the sweep.
	require.False(t, released.Load(), "the second project's embedder was released before the assertion")

	// Now let it finish, and join it before the test returns.
	released.Store(true)
	close(release)
	settle(t, ctx, s, ns, first, second)
}

// blockingEmbedder answers every text at once except those holding `on`, which wait for
// release. It embeds with HashEmbedder, so the vectors are the ordinary stand-in's.
type blockingEmbedder struct {
	HashEmbedder
	on      string
	release <-chan struct{}
}

func (b blockingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	if strings.Contains(text, b.on) {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.HashEmbedder.Embed(ctx, text)
}
