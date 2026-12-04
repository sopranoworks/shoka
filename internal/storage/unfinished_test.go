package storage

// A move or rename left unfinished, and what becomes of the names it concerns and of the grants
// that follow them.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/reposcaffold"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusing is grants whose rewrite is refused while its switch is on.
func refusing(of map[string]string) (*grants, *atomic.Bool) {
	var on atomic.Bool
	on.Store(true)
	g := &grants{of: of}
	g.before = func(string, string) error {
		if on.Load() {
			return errors.New("the account store refused")
		}
		return nil
	}
	return g, &on
}

// unfinishedRename leaves ns/a renamed to ns/a2 on disk with alice's grant still under ns/a.
func unfinishedRename(t *testing.T) (*FSGitStorage, string, *grants, *atomic.Bool) {
	t.Helper()
	dir := t.TempDir()
	s := startedStore(t, dir)
	seedProject(t, s, "ns", "a", "doc.md", "the first a\n")
	seedProject(t, s, "ns", "b", "doc.md", "of b\n")
	_, err := s.CreateNamespace("dst")
	require.NoError(t, err)
	g, on := refusing(map[string]string{"ns/a": "alice"})
	s.SetScopeCleaner(g)
	require.Error(t, s.RenameProject(context.Background(), "ns", "a", "a2"))
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	return s, dir, g, on
}

func TestUnfinishedChange_NothingMakesOrTakesItsNamesUntilItIsFinished(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUnfinishedChange_NothingMakesOrTakesItsNamesUntilItIsFinished")()
	ctx := context.Background()
	s, dir, g, on := unfinishedRename(t)
	// A repository put under the old name beside the store, for adoption to find.
	byHand := func() {
		_, err := reposcaffold.Create(dir, "ns", "a", reposcaffold.Options{})
		require.NoError(t, err)
	}
	refused := func(call string, err error) {
		t.Helper()
		if assert.ErrorIs(t, err, ErrUnfinishedChange, call) {
			assert.Contains(t, err.Error(), "the rename of ns/a to ns/a2", call)
		}
	}
	refused("create a project under the old name", s.CreateProject("ns", "a"))
	refused("delete under the new name", s.DeleteProject(ctx, "ns", "a2"))
	refused("rename the new name", s.RenameProject(ctx, "ns", "a2", "a4"))
	refused("rename another onto the old name", s.RenameProject(ctx, "ns", "b", "a"))
	refused("move the new name", s.MoveProject(ctx, "ns", "a2", "dst"))
	refused("rename the namespace", s.RenameNamespace(ctx, "ns", "nt"))
	refused("delete the namespace", s.DeleteNamespace(ctx, "ns"))
	byHand()
	_, err := s.AdoptForeign("ns", "a")
	refused("adopt under the old name", err)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "ns", "a")))
	assert.Equal(t, map[string]string{"ns/a": "alice"}, g.held(), "no grant moved or gone while refused")
	assert.NoError(t, s.DeleteProject(ctx, "ns", "b"), "a name the change does not concern")

	// The account store answers again: the next call on one of the names finishes the change first.
	on.Store(false)
	require.NoError(t, s.CreateProject("ns", "a"))
	assert.Equal(t, map[string]string{"ns/a2": "alice"}, g.held(), "the new ns/a has nothing of alice's")
	noJournals(t, s)
	readsAs(t, s, "ns", "a2", "doc.md", "the first a\n")
}

// The old name holds another project by the time of the start, put there beside the store.
func TestOpRecovery_TheGrantFollowsTheProjectThatWasMoved(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_TheGrantFollowsTheProjectThatWasMoved")()
	_, dir, g, _ := unfinishedRename(t)
	image, at := asCrashed(t, dir), g.held()
	_, err := reposcaffold.Create(image, "ns", "a", reposcaffold.Options{})
	require.NoError(t, err)

	after := &grants{of: at}
	r := restarted(t, image, after)
	assert.Equal(t, map[string]string{"ns/a2": "alice"}, after.held())
	readsAs(t, r, "ns", "a2", "doc.md", "the first a\n")
	noJournals(t, r)
}

// The new name holds another project by the time of the start: what was moved is nowhere.
func TestOpRecovery_NoGrantIsMovedToAnotherProjectUnderTheNewName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_NoGrantIsMovedToAnotherProjectUnderTheNewName")()
	_, dir, g, _ := unfinishedRename(t)
	image, at := asCrashed(t, dir), g.held()
	require.NoError(t, os.RemoveAll(filepath.Join(image, "ns", "a2")))
	_, err := reposcaffold.Create(image, "ns", "a2", reposcaffold.Options{})
	require.NoError(t, err)

	after := &grants{of: at}
	r := restarted(t, image, after)
	assert.Equal(t, map[string]string{"ns/a": "alice"}, after.held())
	assert.ErrorIs(t, r.CreateProject("ns", "a"), ErrUnfinishedChange)
	left, err := r.nsReg.OpJournals()
	require.NoError(t, err)
	assert.Len(t, left, 1, "the entry is kept")
}

func TestOpRecovery_TheNamespaceGrantsFollowTheNamespaceThatWasRenamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_TheNamespaceGrantsFollowTheNamespaceThatWasRenamed")()
	dir := t.TempDir()
	s := startedStore(t, dir)
	seedProject(t, s, "x", "p", "doc.md", "of x\n")
	g, _ := refusing(map[string]string{"x/p": "alice"})
	s.SetScopeCleaner(g)
	require.Error(t, s.RenameNamespace(context.Background(), "x", "y"))
	_, err := s.CreateNamespace("x")
	assert.ErrorIs(t, err, ErrUnfinishedChange)
	assert.ErrorIs(t, s.CreateProject("y", "q"), ErrUnfinishedChange)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	image, at := asCrashed(t, dir), g.held()
	_, err = reposcaffold.Create(image, "x", "p", reposcaffold.Options{})
	require.NoError(t, err)

	after := &grants{of: at}
	r := restarted(t, image, after)
	assert.Equal(t, map[string]string{"y/p": "alice"}, after.held())
	readsAs(t, r, "y", "p", "doc.md", "of x\n")
	noJournals(t, r)
}

// A change stopped before its directory moved is undone, and undoing it moves no grant: what is
// under the name it was going to take was never this project's.
func TestOpRecovery_AChangeUndoneMovesNoGrant(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_AChangeUndoneMovesNoGrant")()
	ctx := context.Background()
	for _, c := range []struct {
		name, stage string
		held        map[string]string
		change      func(*FSGitStorage) error
	}{
		{"a project rename", "change.journaled", map[string]string{"ns/a": "alice", "ns/a2": "bob"},
			func(s *FSGitStorage) error { return s.RenameProject(ctx, "ns", "a", "a2") }},
		{"a project move", "change.journaled", map[string]string{"ns/a": "alice", "dst/a": "bob"},
			func(s *FSGitStorage) error { return s.MoveProject(ctx, "ns", "a", "dst") }},
		{"a namespace rename", "rename.project", map[string]string{"ns/a": "alice", "nt/other": "bob"},
			func(s *FSGitStorage) error { return s.RenameNamespace(ctx, "ns", "nt") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			s := startedStore(t, dir)
			seedProject(t, s, "ns", "a", "doc.md", "of a\n")
			_, err := s.CreateNamespace("dst")
			require.NoError(t, err)
			of := map[string]string{}
			for k, v := range c.held {
				of[k] = v
			}
			g := &grants{of: of}
			s.SetScopeCleaner(g)
			held, release := make(chan struct{}), make(chan struct{})
			hook := func(stage, _, _, _ string) {
				if stage == c.stage {
					close(held)
					<-release
				}
			}
			s.passStep.Store(&hook)
			done := make(chan error, 1)
			go func() { done <- c.change(s) }()
			reaches(t, held, "the change never journaled")
			image, at := asCrashed(t, dir), g.held()
			close(release)
			require.NoError(t, finishes(t, done, "the change did not finish"))

			after := &grants{of: at}
			r := restarted(t, image, after)
			assert.Equal(t, c.held, after.held())
			readsAs(t, r, "ns", "a", "doc.md", "of a\n")
			noJournals(t, r)
		})
	}
}
