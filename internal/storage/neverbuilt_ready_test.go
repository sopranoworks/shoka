package storage

// TestVector_AProjectThatNeverBuildsReadsTheSameDuringAndBetweenPasses is open.md item DI:
// a sweep pass over a project whose chunk store has never existed used to clear readiness
// unconditionally at its own start (clearVectorProjectReady, inside reconcileProjectVectors'
// `st == nil` branch), even though nothing about the previous pass's own conclusion had been
// falsified. A caller asking mid-pass got "still building" (Degraded=true, Unindexed 0); the
// same project asked between passes got the true, larger shortfall (Degraded=false). One
// unchanging state answered two ways, alternating on the sweep's own clock.
//
// This is proved with a permanently-refusing embedder (so no store is ever created) and two
// sweep passes over content that DIFFERS between them (so the second pass's file is not
// skipped by verdictStands and genuinely reaches the embedder), using a gate to hold the
// second pass open at exactly the point its own Embed call is in flight — mid-pass, by
// construction — and reading VectorUnindexed there.

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// gatedRefusingEmbedder always refuses, and blocks inside Embed until told to proceed —
// closing `entered` (once) first, so a caller knows the call has genuinely been reached
// before reading state that depends on it. A refusal is narrowed and retried several times
// per file (vectorNarrowAttempts), so Embed is called more than once; only the FIRST such
// call needs to signal entry.
type gatedRefusingEmbedder struct {
	enteredOnce sync.Once
	entered     chan struct{}
	gate        chan struct{}
	err         error
}

func (e *gatedRefusingEmbedder) Embed(_ context.Context, _ string) (*vector.EvaluationVector, error) {
	e.enteredOnce.Do(func() { close(e.entered) })
	<-e.gate
	return nil, e.err
}

func TestVector_AProjectThatNeverBuildsReadsTheSameDuringAndBetweenPasses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_AProjectThatNeverBuildsReadsTheSameDuringAndBetweenPasses")()
	e := &gatedRefusingEmbedder{entered: make(chan struct{}), gate: make(chan struct{}), err: errors.New("this endpoint refuses everything")}
	close(e.gate) // pass 1 must not block

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "# A\n\nfirst content, permanently refused\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "refusing", Dimensions: 8})

	ctx := context.Background()

	// Pass 1: synchronous (this stand-in has no dispatcher), concludes before returning.
	s.reconcileProjectVectors(ctx, "ns", "proj")
	n1, known1 := s.VectorUnindexed("ns", "proj")
	require.True(t, known1, "the first pass concluded; its shortfall must be known")
	require.Equal(t, 1, n1, "the one document was refused and never indexed")
	require.False(t, s.vectorForRead("ns", "proj") != nil, "guard: no store was ever created")

	// Change the file's content so pass 2's Embed is not skipped by verdictStands (the
	// prior verdict was for the OLD content hash) — this is what makes the gate reachable.
	_, err = s.WriteFileVersioned("ns", "proj", "a.md", "# A\n\nsecond content, also permanently refused\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	e.enteredOnce = sync.Once{}
	e.entered = make(chan struct{})
	e.gate = make(chan struct{}) // unclosed: pass 2's Embed call will block on it
	done := make(chan struct{})
	go func() {
		s.reconcileProjectVectors(ctx, "ns", "proj") // pass 2
		close(done)
	}()

	<-e.entered // deterministic: pass 2 has reached Embed and is now blocked inside it,
	// which is strictly after reconcileProjectVectors' own st==nil branch ran (Embed is
	// step 2; the branch this item is about is step 1) and strictly before this pass's
	// own concludeVectorPass — i.e., genuinely mid-pass.

	n2, known2 := s.VectorUnindexed("ns", "proj")
	require.True(t, known2,
		"mid-pass, the previous pass's own conclusion must still stand: a pass that has "+
			"begun has not falsified it")
	require.Equal(t, 1, n2, "the shortfall read mid-pass must be the same real count, not 0")

	close(e.gate) // let pass 2 finish
	<-done

	n3, known3 := s.VectorUnindexed("ns", "proj")
	require.True(t, known3, "pass 2 concluded too")
	require.Equal(t, 1, n3, "still the one document, now refused under its new content")
}
