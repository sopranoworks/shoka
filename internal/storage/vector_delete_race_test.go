package storage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file is the regression proof for
// directives/2026-07-25-fix-index-delete-race.md — the delete/embed ordering race
// (§2.1 of the write-path-consistency investigation) and its move_file source-path
// variant (§2.4), plus the vecReady relocation transfer (§2 of the fix directive).
//
// The race tests assert ONLY on observable search behavior, so they compile and run
// unchanged with or without the presence guard: they FAIL on pre-guard code (the
// deleted/moved-away path resurfaces as a semantic hit) and PASS with it.

// drainVecItems pulls every currently-queued vector work item without processing it —
// the state where an async embed is enqueued but the worker has not yet run.
func drainVecItems(s *FSGitStorage) []vectorWorkItem {
	var items []vectorWorkItem
	for {
		select {
		case it := <-s.vecQueue:
			items = append(items, it)
		default:
			return items
		}
	}
}

// drainProcessVec drains and synchronously processes every queued item — the
// deterministic stand-in for the background worker catching up.
func drainProcessVec(ctx context.Context, s *FSGitStorage) {
	for _, it := range drainVecItems(s) {
		s.processVectorItem(ctx, it)
	}
}

func hybridHasPath(r HybridSearchResult, path string) bool {
	for _, m := range r.Matches {
		if m.Path == path {
			return true
		}
	}
	return false
}

// TestVectorDeleteEmbedRace reproduces §2.1: write X (embed queued) → delete X (the
// synchronous vectorDelete removes nothing because X is not embedded yet) → the
// worker processes the stale queued embed. Pre-guard, X resurfaces as a semantic hit
// for a path that no longer exists; with the guard it is skipped and dropped.
func TestVectorDeleteEmbedRace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorDeleteEmbedRace")()
	s, _ := setupVectorStore(t)
	ctx := context.Background()

	// Build a store over one keeper so vectorForRead has an index to serve.
	_, err := s.Write(ctx, "", "ns", "proj", "keep.md", "keepbody stable content on disk", nil)
	require.NoError(t, err)
	_ = drainVecItems(s) // discard; we build via reconcile
	s.reconcileProjectVectors(ctx, "ns", "proj")
	require.True(t, s.vectorProjectReady("ns", "proj"))

	// Race: write race.md, capture its still-pending embed, delete it, THEN let the
	// worker process the stale embed. (fakeEmbedder keys the vector on the first
	// `dimensions` bytes; "race" == "race" gives cosine 1.0, so the phantom clears the
	// similarity floor. "race phantom doomed" is not a substring of the content, so
	// this exercises the SEMANTIC path, not an exact match.)
	_, err = s.Write(ctx, "", "ns", "proj", "race.md", "racephantom doomed target body", nil)
	require.NoError(t, err)
	stale := drainVecItems(s)
	require.NotEmpty(t, stale, "race.md's embed must be queued (async) before the delete")
	require.NoError(t, s.Delete(ctx, "", "ns", "proj", "race.md", nil))
	for _, it := range stale {
		s.processVectorItem(ctx, it) // worker catches up AFTER the delete
	}

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "race phantom doomed", "content", 10, "", "")
	require.NoError(t, err)
	assert.False(t, hybridHasPath(res, "race.md"),
		"a file deleted before its async embed ran must NOT resurface as a semantic hit")
}

// TestVectorMoveSourceEmbedRace reproduces the §2.4 variant: an embed queued for a
// path by an earlier write, processed AFTER move_file removed that source path.
func TestVectorMoveSourceEmbedRace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorMoveSourceEmbedRace")()
	s, _ := setupVectorStore(t)
	ctx := context.Background()

	_, err := s.Write(ctx, "", "ns", "proj", "keep.md", "keepbody stable content", nil)
	require.NoError(t, err)
	_ = drainVecItems(s)
	s.reconcileProjectVectors(ctx, "ns", "proj")
	require.True(t, s.vectorProjectReady("ns", "proj"))

	// Write the source, capture its pending embed, THEN move it away.
	_, err = s.Write(ctx, "", "ns", "proj", "msrc.md", "movephantom source body here", nil)
	require.NoError(t, err)
	staleSrc := drainVecItems(s)
	require.NotEmpty(t, staleSrc, "msrc.md's embed must be queued before the move")
	_, _, err = s.Move(ctx, "", "ns", "proj", "msrc.md", "moved/mdst.md", nil)
	require.NoError(t, err)
	for _, it := range staleSrc {
		s.processVectorItem(ctx, it) // stale SOURCE embed, worker catching up
	}
	drainProcessVec(ctx, s) // the move's destination embed

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "move phantom source", "content", 10, "", "")
	require.NoError(t, err)
	assert.False(t, hybridHasPath(res, "msrc.md"),
		"a moved-away source path must NOT resurface as a semantic hit")
	assert.True(t, hybridHasPath(res, "moved/mdst.md"),
		"the move destination must be searchable")
}

// TestExactImmediacyPreserved confirms the guard does not regress the property the
// investigation established as real: mode:"exact" reflects a write/delete/move
// immediately (it reads the working tree; no worker involved).
func TestExactImmediacyPreserved(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExactImmediacyPreserved")()
	s, _ := setupVectorStore(t)
	ctx := context.Background()

	_, err := s.Write(ctx, "", "ns", "proj", "imm.md", "apple immediate body", nil)
	require.NoError(t, err)
	ex, err := exactSearch(s, "ns", "proj", textQuery(t, "apple"), "content")
	require.NoError(t, err)
	assert.Len(t, ex, 1, "a write is exact-searchable immediately, before any embed")

	require.NoError(t, s.Delete(ctx, "", "ns", "proj", "imm.md", nil))
	ex, err = exactSearch(s, "ns", "proj", textQuery(t, "apple"), "content")
	require.NoError(t, err)
	assert.Len(t, ex, 0, "a delete is reflected in exact search immediately")

	_, err = s.Write(ctx, "", "ns", "proj", "b.md", "banana body", nil)
	require.NoError(t, err)
	_, _, err = s.Move(ctx, "", "ns", "proj", "b.md", "c.md", nil)
	require.NoError(t, err)
	exB, _ := exactSearch(s, "ns", "proj", textQuery(t, "b.md"), "filename")
	exC, _ := exactSearch(s, "ns", "proj", textQuery(t, "c.md"), "filename")
	assert.Len(t, exB, 0, "the old path is gone from exact search immediately after a move")
	assert.Len(t, exC, 1, "the new path is exact-searchable immediately after a move")
}

// TestVecReadyTransferOnRelocation proves §2: after rename_project / move_project the
// relocated (intact) vector store's readiness travels to the new key, so hybrid is
// not needlessly "still building", and the stale old-key entry is removed.
func TestVecReadyTransferOnRelocation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVecReadyTransferOnRelocation")()
	build := func(t *testing.T) *FSGitStorage {
		t.Helper()
		s := newEmptyStorage(t)
		s.SetVectorConfig(&VectorIndexConfig{Embedder: newFakeEmbedder(4), Model: "test-model", Dimensions: 4})
		require.NoError(t, s.CreateProject("ns1", "old"))
		_, err := s.Write(context.Background(), "", "ns1", "old", "a.md", "abcd body content", nil)
		require.NoError(t, err)
		require.True(t, s.WaitForWAL(WALDrainCeiling))
		s.reconcileProjectVectors(context.Background(), "ns1", "old")
		require.True(t, s.vectorProjectReady("ns1", "old"))
		return s
	}
	oldKeyGone := func(t *testing.T, s *FSGitStorage) {
		t.Helper()
		s.vecStoreMu.Lock()
		_, present := s.vecPass[projectKey("ns1", "old")]
		s.vecStoreMu.Unlock()
		assert.False(t, present, "the stale old-key vecPass entry must be deleted, not left as garbage")
	}

	t.Run("rename_project", func(t *testing.T) {
		s := build(t)
		require.NoError(t, s.RenameProject(context.Background(), "ns1", "old", "new"))
		assert.True(t, s.vectorProjectReady("ns1", "new"), "readiness transfers to the renamed key")
		oldKeyGone(t, s)
	})

	t.Run("move_project", func(t *testing.T) {
		s := build(t)
		_, nerr := s.CreateNamespace("ns2")
		require.NoError(t, nerr)
		require.NoError(t, s.MoveProject(context.Background(), "ns1", "old", "ns2"))
		assert.True(t, s.vectorProjectReady("ns2", "old"), "readiness transfers to the moved key")
		oldKeyGone(t, s)
	})
}

// A delete that arrives between a stale embed's look at the working tree and its write of the
// store does not leave the file in the index: the look and the write are one under the file's
// lock, and the delete comes after both.
func TestVectorDeleteBetweenTheLookAndTheWrite(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorDeleteBetweenTheLookAndTheWrite")()
	s, _ := setupVectorStore(t)
	ctx := context.Background()
	_, err := s.Write(ctx, "", "ns", "proj", "keep.md", "keepbody stable content on disk", nil)
	require.NoError(t, err)
	_ = drainVecItems(s)
	s.reconcileProjectVectors(ctx, "ns", "proj")
	require.True(t, s.vectorProjectReady("ns", "proj"))

	_, err = s.Write(ctx, "", "ns", "proj", "race.md", "racephantom doomed target body", nil)
	require.NoError(t, err)
	stale := drainVecItems(s)
	require.Len(t, stale, 1)

	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func(stage, _, _, item string) {
		if stage == "vector.put" && item == "race.md" {
			once.Do(func() { close(held); <-release })
		}
	}
	s.passStep.Store(&hook)
	embedded := make(chan struct{})
	go func() { defer close(embedded); s.processVectorItem(ctx, stale[0]) }()
	<-held

	deleted := make(chan error, 1)
	go func() { deleted <- s.Delete(ctx, "", "ns", "proj", "race.md", nil) }()
	select {
	case err = <-deleted:
		deleted <- err
	// CONFIGURED: the time a delete that is not made to wait is given to finish inside the hold.
	case <-time.After(2 * time.Second):
	}
	close(release)
	<-embedded
	require.NoError(t, <-deleted)

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "race phantom doomed", "content", 10, "", "")
	require.NoError(t, err)
	assert.False(t, hybridHasPath(res, "race.md"), "a deleted file is a semantic hit")
}
