package storage

// Two journaled changes unfinished at once, and the startup recovery that finds them. A change
// is held where it is, the base directory is copied as the crash would leave it, and the copy
// is started.

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// grants stands for the account stores' grants on projects: whose each project is.
type grants struct {
	mu     sync.Mutex
	of     map[string]string
	before func(oldKey, newKey string) error // run before a rewrite; an error refuses it
}

func (g *grants) RewriteProject(oldNs, oldProj, newNs, newProj string) error {
	if g.before != nil {
		if err := g.before(oldNs+"/"+oldProj, newNs+"/"+newProj); err != nil {
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if who, ok := g.of[oldNs+"/"+oldProj]; ok {
		delete(g.of, oldNs+"/"+oldProj)
		g.of[newNs+"/"+newProj] = who
	}
	return nil
}
func (g *grants) RewriteNamespace(oldNs, newNs string) error {
	if g.before != nil {
		if err := g.before(oldNs, newNs); err != nil {
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, who := range g.of {
		if rest, ok := strings.CutPrefix(k, oldNs+"/"); ok {
			delete(g.of, k)
			g.of[newNs+"/"+rest] = who
		}
	}
	return nil
}
func (g *grants) PurgeProject(string, string) error { return nil }
func (g *grants) PurgeNamespace(string) error       { return nil }

func (g *grants) held() map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]string{}
	for k, v := range g.of {
		out[k] = v
	}
	return out
}

func startedStore(t *testing.T, dir string) *FSGitStorage {
	t.Helper()
	s, err := NewFSGitStorageWithOptions(dir, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// asCrashed is the base directory as it stands, in a directory of its own.
func asCrashed(t *testing.T, dir string) string {
	t.Helper()
	image := t.TempDir()
	require.NoError(t, os.CopyFS(image, os.DirFS(dir)))
	return image
}

func restarted(t *testing.T, image string, g *grants) *FSGitStorage {
	t.Helper()
	s := startedStore(t, image)
	s.SetScopeCleaner(g)
	s.StartupInit(context.Background())
	return s
}

func projectsOf(t *testing.T, s *FSGitStorage, ns string) []string {
	t.Helper()
	got, err := s.ListProjects(ns)
	require.NoError(t, err)
	registered, _, err := s.nsReg.Get(ns)
	require.NoError(t, err)
	assert.ElementsMatch(t, got, registered.Projects, "%s: the directory and the registry", ns)
	return got
}

func readsAs(t *testing.T, s *FSGitStorage, ns, proj, path, want string) {
	t.Helper()
	got, err := s.ReadFile(ns, proj, path)
	require.NoError(t, err, "%s/%s", ns, proj)
	assert.Equal(t, want, got, "%s/%s", ns, proj)
}

func noJournals(t *testing.T, s *FSGitStorage) {
	t.Helper()
	left, err := s.nsReg.OpJournals()
	require.NoError(t, err)
	assert.Empty(t, left, "journal entries left after the recovery")
}

func TestOpRecovery_TwoChangesToDifferentProjectsOfANamespace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_TwoChangesToDifferentProjectsOfANamespace")()
	ctx := context.Background()
	dir := t.TempDir()
	s := startedStore(t, dir)
	seedProject(t, s, "ns", "a", "doc.md", "of a\n")
	seedProject(t, s, "ns", "b", "doc.md", "of b\n")
	_, err := s.CreateNamespace("dst")
	require.NoError(t, err)

	// The rename of a has taken its directory; the move of b has only journaled.
	moved, journaled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	g := &grants{of: map[string]string{"ns/a": "alice", "ns/b": "bob"}}
	g.before = func(oldKey, _ string) error {
		if oldKey == "ns/a" {
			close(moved)
			<-release
		}
		return nil
	}
	s.SetScopeCleaner(g)
	hook := func(stage, ns, proj, _ string) {
		if stage == "change.journaled" && proj == "b" {
			close(journaled)
			<-release
		}
	}
	s.passStep.Store(&hook)
	renamed, movedB := make(chan error, 1), make(chan error, 1)
	go func() { renamed <- s.RenameProject(ctx, "ns", "a", "a2") }()
	reaches(t, moved, "the rename never came to its grants")
	go func() { movedB <- s.MoveProject(ctx, "ns", "b", "dst") }()
	reaches(t, journaled, "the move never journaled")
	image, at := asCrashed(t, dir), g.held()
	close(release)
	require.NoError(t, finishes(t, renamed, "the rename did not finish"))
	require.NoError(t, finishes(t, movedB, "the move did not finish"))

	after := &grants{of: at}
	r := restarted(t, image, after)
	assert.Equal(t, []string{"a2", "b"}, projectsOf(t, r, "ns"), "the rename finished, the move undone")
	assert.Empty(t, projectsOf(t, r, "dst"))
	readsAs(t, r, "ns", "a2", "doc.md", "of a\n")
	readsAs(t, r, "ns", "b", "doc.md", "of b\n")
	assert.Equal(t, map[string]string{"ns/a2": "alice", "ns/b": "bob"}, after.held())
	noJournals(t, r)
}

func TestOpRecovery_ASecondChangeOfTheSameProjectWaitingAtTheCrash(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_ASecondChangeOfTheSameProjectWaitingAtTheCrash")()
	ctx := context.Background()
	dir := t.TempDir()
	s := startedStore(t, dir)
	seedProject(t, s, "ns", "a", "doc.md", "of a\n")

	moved, release := make(chan struct{}), make(chan struct{})
	g := &grants{of: map[string]string{"ns/a": "alice"}}
	g.before = func(_, newKey string) error {
		if newKey == "ns/a2" {
			close(moved)
			<-release
		}
		return nil
	}
	s.SetScopeCleaner(g)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- s.RenameProject(ctx, "ns", "a", "a2") }()
	reaches(t, moved, "the rename never came to its grants")
	go func() { second <- s.RenameProject(ctx, "ns", "a", "a3") }()
	comes(t, func() bool { return s.life.waiting.Load() > 0 }, "the second rename never came to wait")
	image, at := asCrashed(t, dir), g.held()
	close(release)
	require.NoError(t, finishes(t, first, "the first rename did not finish"))
	err := finishes(t, second, "the second rename did not finish")
	require.True(t, errors.Is(err, ErrProjectNotFound), "the second finds nothing to rename: %v", err)

	after := &grants{of: at}
	r := restarted(t, image, after)
	assert.Equal(t, []string{"a2"}, projectsOf(t, r, "ns"))
	readsAs(t, r, "ns", "a2", "doc.md", "of a\n")
	assert.Equal(t, map[string]string{"ns/a2": "alice"}, after.held())
	noJournals(t, r)
}

// A change that fails after its directory has moved leaves its journal for the next start to
// finish. A second change taking the same name before that start does not lose it.
func TestOpRecovery_ASecondChangeOfTheSameNameBeforeTheFirstIsFinished(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpRecovery_ASecondChangeOfTheSameNameBeforeTheFirstIsFinished")()
	ctx := context.Background()
	dir := t.TempDir()
	s := startedStore(t, dir)
	seedProject(t, s, "ns", "a", "doc.md", "the first a\n")

	g := &grants{of: map[string]string{"ns/a": "alice"}}
	g.before = func(_, newKey string) error {
		if newKey == "ns/a2" {
			return errors.New("the account store refused")
		}
		return nil
	}
	s.SetScopeCleaner(g)
	err := s.RenameProject(ctx, "ns", "a", "a2")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "grant rewrite"), "%v", err)

	// The name is free again: another project is made under it, and renamed.
	second := s.CreateProject("ns", "a")
	if second == nil {
		_, werr := s.Write(ctx, "", "ns", "a", "doc.md", "the second a\n", nil)
		require.NoError(t, werr)
		second = s.RenameProject(ctx, "ns", "a", "a3")
	}
	t.Logf("the second change of the name: %v", second)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	image, at := asCrashed(t, dir), g.held()

	after := &grants{of: at}
	r := restarted(t, image, after)
	readsAs(t, r, "ns", "a2", "doc.md", "the first a\n")
	assert.Equal(t, "alice", after.held()["ns/a2"], "alice's grant belongs to the project it was given for; grants: %v", after.held())
	noJournals(t, r)
}
