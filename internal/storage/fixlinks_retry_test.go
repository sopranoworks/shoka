package storage

// A link repair that is owed after a move is a record until it has been made: a referrer being
// edited, a stop of the server or a renaming of the project puts it off and does not drop it.

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// CONFIGURED: the sweep's own interval, shortened so a retry comes within a test.
const repairSoon = 20 * time.Millisecond

func linkedAndMoved(t *testing.T, s *FSGitStorage, moves ...string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(ctx, "", "ns", "proj", "ref.md", "see [t]("+moves[0]+")", nil)
	require.NoError(t, err)
	_, err = s.Write(ctx, "", "ns", "proj", moves[0], "# Moved", nil)
	require.NoError(t, err)
	for i := 1; i < len(moves); i++ {
		_, _, err = s.Move(ctx, "", "ns", "proj", moves[i-1], moves[i], nil)
		require.NoError(t, err)
	}
}

func sweeping(t *testing.T, s *FSGitStorage) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.StartIndexSweep(ctx, repairSoon)
	t.Cleanup(func() { cancel(); s.idxSweepWG.Wait() })
}

func linkBecomes(t *testing.T, s *FSGitStorage, project, want string) {
	t.Helper()
	comes(t, func() bool {
		body, _, err := s.ReadFileWithETag("ns", project, "ref.md")
		return err == nil && body == want
	}, "the referrer never came to read "+want)
}

// A repair that meets a concurrent edit of the referrer is made at a later pass, over the edit.
func TestFixLinksRetry_AfterAnEditOfTheReferrer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixLinksRetry_AfterAnEditOfTheReferrer")()
	s, _ := newStore(t, Options{})
	linkedAndMoved(t, s, "old.md", "new.md")
	var once sync.Once
	edited := make(chan error, 1)
	hook := func(stage, namespace, project, item string) {
		if stage == "fixlinks.write" && item == "ref.md" {
			once.Do(func() {
				_, err := s.Write(context.Background(), "", namespace, project, item, "see [t](old.md), edited", nil)
				edited <- err
			})
		}
	}
	s.passStep.Store(&hook)
	sweeping(t, s)
	require.NoError(t, <-edited)
	linkBecomes(t, s, "proj", "see [t](new.md), edited")
}

// A repair owed when the server stops is made after it starts again.
func TestFixLinksRetry_AfterARestart(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixLinksRetry_AfterARestart")()
	s, dir := newStore(t, Options{})
	linkedAndMoved(t, s, "old.md", "new.md")
	drain(t, s)
	require.NoError(t, s.Close())

	again, err := NewFSGitStorageWithOptions(dir, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = again.Close() })
	again.StartupInit(context.Background())
	sweeping(t, again)
	linkBecomes(t, again, "proj", "see [t](new.md)")
}

// The repair goes with its project when that is renamed.
func TestFixLinksRetry_AfterARenameOfTheProject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixLinksRetry_AfterARenameOfTheProject")()
	s, _ := newStore(t, Options{})
	linkedAndMoved(t, s, "old.md", "new.md")
	require.NoError(t, s.RenameProject(context.Background(), "ns", "proj", "other"))
	sweeping(t, s)
	linkBecomes(t, s, "other", "see [t](new.md)")
}

// Two moves of one file before either repair is made: the referrer comes to the last name.
func TestFixLinksRetry_ASecondMoveBeforeTheRepair(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixLinksRetry_ASecondMoveBeforeTheRepair")()
	s, _ := newStore(t, Options{})
	linkedAndMoved(t, s, "a.md", "b.md", "c.md")
	sweeping(t, s)
	linkBecomes(t, s, "proj", "see [t](c.md)")
}

// A name that has a file again is owed nothing: its links point at what is there.
func TestFixLinksRetry_ANameThatHasAFileAgainIsLeft(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixLinksRetry_ANameThatHasAFileAgainIsLeft")()
	s, dir := newStore(t, Options{})
	linkedAndMoved(t, s, "old.md", "new.md")
	_, err := s.Write(context.Background(), "", "ns", "proj", "old.md", "# Another", nil)
	require.NoError(t, err)
	s.repairLinks(context.Background())
	body, _, err := s.ReadFileWithETag("ns", "proj", "ref.md")
	require.NoError(t, err)
	require.Equal(t, "see [t](old.md)", body)
	_, err = os.Stat(filepath.Join(dir, "ns", "proj", "old.md"))
	require.NoError(t, err)
	owed, err := s.nsReg.LinkRepairs()
	require.NoError(t, err)
	require.Empty(t, owed)
}
