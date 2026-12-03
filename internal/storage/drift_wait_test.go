package storage

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// manyDocs is a project with many documents ahead of and behind any one a check is held at.
func manyDocs(t *testing.T) *FSGitStorage {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	body := strings.Repeat("a line of a document\n", 12000)
	for i := 0; i < 200; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", fmt.Sprintf("d%03d.md", i), body, nil)
		require.NoError(t, err)
	}
	drain(t, s)
	return s
}

// A write to the project a drift check is comparing is answered while the check is held between
// two of its files: it waits for at most the look at one file. A held check does not go on, so a
// write that needed it to would have no answer however long it was given.
func TestDrift_ACheckDoesNotMakeAWriteWaitForItsLength(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrift_ACheckDoesNotMakeAWriteWaitForItsLength")()
	s := manyDocs(t)
	held, release := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	hook := func(stage, _, _, _ string) {
		if stage == "drift.verify" && seen.Add(1) == 20 {
			close(held)
			<-release
		}
	}
	s.passStep.Store(&hook)
	checked := make(chan error, 1)
	go func() {
		_, err := s.DetectDrift("ns", "proj")
		checked <- err
	}()
	select {
	case <-held:
	case err := <-checked:
		t.Fatalf("the check ended without being held: %v", err)
	}

	wrote := make(chan error, 1)
	go func() {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", "during.md", "written while the project is checked\n", nil)
		wrote <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), passHang)
	defer cancel()
	answered := true
	select {
	case err := <-wrote:
		require.NoError(t, err)
	case <-ctx.Done():
		answered = false
	}
	close(release)
	require.NoError(t, <-checked, "the check")
	require.True(t, answered, "the write had no answer while the check was held")
}

// Writes and moves that land while a check is between two files, over files it has compared and
// files it has not, do not make it call the project corrupted.
func TestDrift_WritesAndMovesDuringACheckAreNotCorruption(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrift_WritesAndMovesDuringACheckAreNotCorruption")()
	ctx := context.Background()
	s := manyDocs(t)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func(stage, _, _, item string) {
		if stage == "drift.verify" && item == "d100.md" {
			once.Do(func() { close(held); <-release })
		}
	}
	s.passStep.Store(&hook)
	type verdict struct {
		sum DriftSummary
		err error
	}
	checked := make(chan verdict, 1)
	go func() {
		sum, err := s.DetectDrift("ns", "proj")
		checked <- verdict{sum, err}
	}()
	<-held

	for _, p := range []string{"d010.md", "d100.md", "d150.md", "new.md"} {
		_, err := s.Write(ctx, "sess", "ns", "proj", p, "landed during the check\n", nil)
		require.NoError(t, err)
	}
	for from, to := range map[string]string{"d020.md": "moved-compared.md", "d160.md": "moved-uncompared.md"} {
		_, _, err := s.Move(ctx, "sess", "ns", "proj", from, to, nil)
		require.NoError(t, err)
	}
	close(release)

	got := <-checked
	require.NoError(t, got.err)
	assert.Equal(t, StateHealthy, got.sum.State)
	assert.Empty(t, got.sum.Modified)
	assert.Empty(t, got.sum.Deleted)
	assert.Equal(t, StateHealthy, s.State("ns", "proj"))
	assert.Zero(t, s.catInvariantViolations.Load())
}
