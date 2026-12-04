package storage

// States the rest of the suite meets only in an easy form: a backlog, a pool with no free
// worker, an embedder that never answers while writes keep coming, a repository that cannot be
// written, a disk that is full or read-only, a long history, a full deleted-file log, a large
// project. Each is put there once. Nothing here is load or repetition.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/sopranoworks/shoka/internal/storage/deletedlog"
	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/internal/storage/walworker"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A backlog of one project's commits does not hold up a call about another project.
func TestWorstCase_ABacklogElsewhereDoesNotHoldTheDeletedList(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ABacklogElsewhereDoesNotHoldTheDeletedList")()
	f := newPassFixture(t)
	gone(f, "other/small", "gone.md")
	gate := heldCommit(f)
	answeredWhile(t, f, "other/small", []passCall{{name: "list the deleted files",
		run: func(s *FSGitStorage, ns, proj string) error {
			_, err := s.ListDeleted(ns, proj)
			return err
		}}}, func() { close(gate) })
}

// With a project's share of the write-ahead log at its cap, a write to it is refused in the
// documented words and changes nothing, reads answer, another project's writes are accepted, and
// its own are again once the backlog has landed.
//
// Changed 2026-12-04: it required the other project's write to be refused, the cap being one for
// the whole store. One project's backlog no longer stops another.
func TestWorstCase_ABacklogAtItsCap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ABacklogAtItsCap")()
	ctx := context.Background()
	s, dir := newStore(t, Options{WALMaxEntries: 8})
	require.NoError(t, s.CreateProject("ns", "big"))
	require.NoError(t, s.CreateProject("other", "small"))
	_, err := s.Write(ctx, "", "other", "small", "kept.md", "kept\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	gate := make(chan struct{})
	hold := func(e wal.Entry) { <-gate }
	s.holdCommit.Store(&hold)
	for i := 0; i < 8; i++ {
		_, err := s.Write(ctx, "", "ns", "big", fmt.Sprintf("f%d.md", i), "x\n", nil)
		require.NoError(t, err)
	}
	_, err = s.Write(ctx, "", "ns", "big", "refused.md", "x\n", nil)
	assert.ErrorIs(t, err, ErrWriteDisabled)
	assert.NoFileExists(t, filepath.Join(dir, "ns", "big", "refused.md"))
	assert.True(t, s.WALWriteDisabled())
	_, err = s.Write(ctx, "", "other", "small", "beside.md", "x\n", nil)
	assert.NoError(t, err, "a project with no backlog")
	content, err := s.ReadFile("other", "small", "kept.md")
	require.NoError(t, err)
	assert.Equal(t, "kept\n", content)
	close(gate)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	_, err = s.Write(ctx, "", "ns", "big", "after.md", "x\n", nil)
	assert.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
}

// With more projects than there are commit workers and every worker held, a write and a read of
// one more project answer, and every write lands once the commits go on.
func TestWorstCase_EveryCommitWorkerHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_EveryCommitWorkerHeld")()
	ctx := context.Background()
	s, _ := newStore(t, Options{})
	const workers = 8 // the pool's default ceiling
	for i := 0; i <= workers; i++ {
		require.NoError(t, s.CreateProject("ns", fmt.Sprintf("p%02d", i)))
	}
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	gate := make(chan struct{})
	hold := func(e wal.Entry) { <-gate }
	s.holdCommit.Store(&hold)
	for i := 0; i < workers; i++ {
		_, err := s.Write(ctx, "", "ns", fmt.Sprintf("p%02d", i), "held.md", "x\n", nil)
		require.NoError(t, err)
	}
	last := fmt.Sprintf("p%02d", workers)
	comes(t, func() bool { return int(s.pool.Stats().ActiveWorkers) == workers }, "the workers were never all held")
	done := make(chan error, 1)
	go func() {
		_, err := s.Write(ctx, "", "ns", last, "after.md", "y\n", nil)
		if err == nil {
			_, err = s.ReadFile("ns", last, "after.md")
		}
		done <- err
	}()
	answered := answersWhileHeld(t, done)
	t.Logf("with %d workers held, commits still waiting in %s: %d", workers, last, s.wal.PendingInProject("ns", last, s.wal.NextSeq()))
	close(gate)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	assert.True(t, answered, "the write and read had no answer while every worker was held")
}

// An embedder that never answers while more writes arrive than its queue holds: every write
// answers, and once it answers again one sweep leaves nothing unindexed.
func TestWorstCase_AnEmbedderThatNeverAnswersWhileWritesArrive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_AnEmbedderThatNeverAnswersWhileWritesArrive")()
	const writes = 600
	e := newStandInEndpoint(4)
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: e.dims})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)
	release := e.holdsCallers()

	wrote := make(chan error, 1)
	go func() {
		for i := 0; i < writes; i++ {
			if _, err := s.Write(context.Background(), "", "ns", "proj", fmt.Sprintf("d%03d.md", i), fmt.Sprintf("document %d\n", i), nil); err != nil {
				wrote <- err
				return
			}
		}
		wrote <- nil
	}()
	require.NoError(t, finishes(t, wrote, "a write had no answer while the embedder did not answer"))
	_, dropped, _, _, _, _ := s.VectorCounters()
	require.Positive(t, dropped, "the state was not reached: nothing overflowed the queue")
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))

	e.servesAgain(release)
	s.reconcileProjectVectors(context.Background(), "ns", "proj")
	n, known := s.VectorUnindexed("ns", "proj")
	require.True(t, known)
	assert.Zero(t, n, "documents left unindexed after the embedder answered again")
}

// A repository that cannot be written, for longer than any number of attempts: the answered
// write stays in the log, the project is reported unhealthy, and when the fault clears the
// write lands in HEAD. Nothing of it goes to lost+found.
func TestWorstCase_ARepositoryThatCannotBeWritten(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ARepositoryThatCannotBeWritten")()
	ctx := context.Background()
	for _, fault := range []struct{ name, broken string }{
		{"the objects cannot be written", filepath.Join(".git", "objects")},
		{"the repository is not there", ".git"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			// CONFIGURED: the pool's own backoff, shortened so many attempts are made in the test.
			s, dir := newStore(t, Options{WALWorker: walworker.Config{BackoffInitial: time.Millisecond, BackoffMax: time.Millisecond}})
			require.NoError(t, s.CreateProject("ns", "proj"))
			_, err := s.Write(ctx, "", "ns", "proj", "first.md", "first\n", nil)
			require.NoError(t, err)
			require.True(t, s.WaitForWAL(walDrainCeilingSweep))
			held := make(chan struct{})
			hold := func(wal.Entry) { <-held }
			s.holdCommit.Store(&hold)
			_, err = s.Write(ctx, "", "ns", "proj", "answered.md", "answered\n", nil)
			require.NoError(t, err)
			broken := filepath.Join(dir, "ns", "proj", fault.broken)
			aside := filepath.Join(t.TempDir(), "aside")
			require.NoError(t, os.Rename(broken, aside))
			if fault.broken != ".git" {
				require.NoError(t, os.WriteFile(broken, []byte("not a directory"), 0o644))
			}
			close(held)
			comes(t, func() bool {
				q, _ := s.QuarantineStats()
				return q > 0 || s.WorkerStats().CommitsFailed > 30
			}, "the commit was neither retried nor given up")

			q, _ := s.QuarantineStats()
			assert.Zero(t, q, "an answered write was given up")
			assert.Empty(t, lostCopies(t, dir, "answered\n"), "an answered write went to lost+found")
			health := s.CheckNamespaceHealth("ns")
			assert.False(t, health.Healthy, "the namespace while a commit cannot land: %+v", health)

			if fault.broken != ".git" {
				require.NoError(t, os.Remove(broken))
			}
			require.NoError(t, os.Rename(aside, broken))
			assert.True(t, s.WaitForWAL(walDrainCeilingSweep), "the log did not drain once the fault cleared")
			head, inHead := headContent(t, filepath.Join(dir, "ns", "proj"), "answered.md")
			assert.True(t, inHead && head == "answered\n", "the answered write is in HEAD once the fault clears: %v %q", inHead, head)
			comes(t, func() bool { return s.CheckNamespaceHealth("ns").Healthy }, "the namespace did not become healthy again")
			_, err = s.Write(ctx, "", "ns", "proj", "later.md", "later\n", nil)
			require.NoError(t, err)
			require.True(t, s.WaitForWAL(walDrainCeilingSweep))
		})
	}
}

// lostCopies are the files under lost+found that hold content.
func lostCopies(t *testing.T, dir, content string) []string {
	t.Helper()
	var found []string
	require.NoError(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.Contains(p, ".shoka-lostfound") {
			if b, rerr := os.ReadFile(p); rerr == nil && string(b) == content {
				found = append(found, strings.TrimPrefix(p, dir))
			}
		}
		return nil
	}))
	return found
}

const diskChild = "SHOKA_TEST_DISK_CHILD"

// inAChild runs the rest of the test in a process of its own, which can be given a disk that
// is full or refused the right to write without that falling on any other test.
func inAChild(t *testing.T) bool {
	t.Helper()
	if os.Getenv(diskChild) == t.Name() {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), diskChild+"="+t.Name())
	out, err := cmd.CombinedOutput()
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(l, "time=") && !strings.Contains(l, "SHOKA_SPAN") {
			lines = append(lines, l)
		}
	}
	t.Logf("in the child:\n%s", strings.Join(lines, "\n"))
	assert.NoError(t, err, "the child")
	return false
}

// untouched asserts that a refused write left the project as it was.
func untouched(t *testing.T, s *FSGitStorage, dir, was string) {
	t.Helper()
	got, err := s.ReadFile("ns", "proj", "a.md")
	assert.NoError(t, err)
	assert.True(t, got == was, "the file holds %d bytes, not the %d it held", len(got), len(was))
	assert.NoFileExists(t, filepath.Join(dir, "ns", "proj", "new.md"))
	temps, err := filepath.Glob(filepath.Join(dir, "ns", "proj", ".tmp-write-*"))
	assert.NoError(t, err)
	assert.Empty(t, temps, "temporary files left")
	assert.Zero(t, s.wal.PendingCount(), "entries left in the write-ahead log")
}

// A disk with no room for the file, and one with room for the file but not for its record in
// the write-ahead log: write and patch are refused and the project is as it was.
func TestWorstCase_AFullDisk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_AFullDisk")()
	if !inAChild(t) {
		return
	}
	ctx := context.Background()
	s, dir := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	was := "KEEP\n"
	_, err := s.Write(ctx, "", "ns", "proj", "a.md", was, nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))

	// No file may grow past this; a write that would is refused as on a full disk.
	const room = 4 << 20
	signal.Ignore(syscall.SIGXFSZ)
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: room, Max: room}))
	for _, c := range []struct {
		name string
		size int
	}{{"no room for the file", 2 * room}, {"no room for the record", room - room/8}} {
		large := strings.Repeat("y", c.size)
		_, werr := s.Write(ctx, "", "ns", "proj", "new.md", large, nil)
		assert.Error(t, werr, "%s: write", c.name)
		t.Logf("%s: write: %v", c.name, werr)
		untouched(t, s, dir, was)
		_, perr := s.PatchFile(ctx, "", "ns", "proj", "a.md", "KEEP", large, nil)
		assert.Error(t, perr, "%s: patch", c.name)
		untouched(t, s, dir, was)
	}
	_, err = s.Write(ctx, "", "ns", "proj", "after.md", "after\n", nil)
	assert.NoError(t, err, "a small write afterwards")
	assert.True(t, s.WaitForWAL(walDrainCeilingSweep))
}

// A project directory, and then a write-ahead log, that may not be written: a write is refused
// and the project is as it was.
func TestWorstCase_AReadOnlyDirectory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_AReadOnlyDirectory")()
	if !inAChild(t) {
		return
	}
	if os.Geteuid() == 0 {
		// Permissions do not refuse root: give the right up, in this child only.
		require.NoError(t, syscall.Setgid(65534))
		require.NoError(t, syscall.Setuid(65534))
	}
	ctx := context.Background()
	s, dir := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	was := "KEEP\n"
	_, err := s.Write(ctx, "", "ns", "proj", "a.md", was, nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))

	var logDirs []string
	require.NoError(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && strings.Contains(strings.ToLower(strings.TrimPrefix(p, dir)), "wal") {
			logDirs = append(logDirs, p)
		}
		return nil
	}))
	require.NotEmpty(t, logDirs, "the write-ahead log's directory was not found")
	for _, c := range []struct {
		name string
		dirs []string
	}{{"the project directory", []string{filepath.Join(dir, "ns", "proj")}}, {"the write-ahead log", logDirs}} {
		for _, d := range c.dirs {
			require.NoError(t, os.Chmod(d, 0o555))
		}
		_, werr := s.Write(ctx, "", "ns", "proj", "new.md", "new\n", nil)
		_, perr := s.PatchFile(ctx, "", "ns", "proj", "a.md", "KEEP", "LOSE", nil)
		derr := s.Delete(ctx, "", "ns", "proj", "a.md", nil)
		for _, d := range c.dirs {
			require.NoError(t, os.Chmod(d, 0o755))
		}
		t.Logf("%s read-only: write: %v; patch: %v; delete: %v", c.name, werr, perr, derr)
		assert.Error(t, werr, "%s: write", c.name)
		assert.Error(t, perr, "%s: patch", c.name)
		assert.Error(t, derr, "%s: delete", c.name)
		untouched(t, s, dir, was)
	}
}

// A long history, with the file asked about touched only at its start: history, changes since
// and a diff across all of it answer exactly.
func TestWorstCase_ALongHistory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ALongHistory")()
	const commits = 600
	ctx := context.Background()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(ctx, "", "ns", "proj", "first.md", "first\n", nil)
	require.NoError(t, err)
	_, err = s.Write(ctx, "", "ns", "proj", "hot.md", "version 0\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	start, err := s.GetHistory(context.Background(), "ns", "proj", "hot.md", 1)
	require.NoError(t, err)
	for i := 1; i <= commits; i++ {
		_, err := s.Write(ctx, "", "ns", "proj", "hot.md", fmt.Sprintf("version %d\n", i), nil)
		require.NoError(t, err)
		if i%200 == 0 {
			require.True(t, s.WaitForWAL(walDrainCeilingSweep))
		}
	}
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))

	first, err := s.GetHistory(context.Background(), "ns", "proj", "first.md", 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	all, err := s.GetHistory(context.Background(), "ns", "proj", "hot.md", commits+10)
	require.NoError(t, err)
	assert.Len(t, all, commits+1)
	changes, err := s.ListFilesSince(context.Background(), "ns", "proj", start[0].Hash)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, FileChange{Path: "hot.md", Hash: all[0].Hash, Kind: "modified"}, changes[0])
	diff, err := s.DiffVersions(ctx, "ns", "proj", "hot.md", start[0].Hash, all[0].Hash)
	require.NoError(t, err)
	assert.Equal(t, "modified", diff.Status)
	assert.Empty(t, diff.Suppressed)
	assert.NotEmpty(t, diff.Hunks)
}

// A deleted-file log full at its default size: one more delete is listed, the oldest record
// gives way, and the list is the size of the cap.
func TestWorstCase_AFullDeletedLog(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_AFullDeletedLog")()
	f := newPassFixture(t)
	s := f.s
	gone(f, "ns/beside", "seed.md")
	st, err := s.deletedLogFor("ns", "beside")
	require.NoError(t, err)
	limit := s.deletedLogMaxEntries
	records := make([]deletedlog.DeletedRecord, limit)
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range records {
		records[i] = deletedlog.DeletedRecord{Path: fmt.Sprintf("old%05d.md", i), DeletionCommit: strings.Repeat("0", 40), DeletedAt: old.Add(time.Duration(i) * time.Second)}
	}
	require.NoError(t, st.ReplaceAll(records, limit))
	gone(f, "ns/beside", "newest.md")
	listed, err := s.ListDeleted("ns", "beside")
	require.NoError(t, err)
	assert.Len(t, listed, limit)
	paths := map[string]bool{}
	for _, d := range listed {
		paths[d.Path] = true
	}
	assert.True(t, paths["newest.md"], "the newest delete is listed")
	assert.False(t, paths["old00000.md"], "the oldest record gave way")
}

// A project of many files: a write lands, a read and a listing answer, and the project is
// renamed and deleted.
func TestWorstCase_AProjectOfManyFiles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_AProjectOfManyFiles")()
	const files = 20000
	ctx := context.Background()
	s, dir := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(ctx, "", "ns", "proj", "seed.md", "seed\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	for i := 0; i < files; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "ns", "proj", fmt.Sprintf("seed%05d.md", i)), []byte("x\n"), 0o644))
	}
	// Committed as they are, in one commit, as the tracked state of the project.
	commitAsTheyAre(t, filepath.Join(dir, "ns", "proj"))
	// The catalog is disposable: made anew, it is filled from the repository.
	s.evictProjectHandles("ns", "proj")
	require.NoError(t, os.Remove(s.catalogPath("ns", "proj")))
	began := time.Now()
	_, err = s.DetectDrift("ns", "proj")
	require.NoError(t, err)
	t.Logf("the catalog was filled within %v", time.Since(began))
	_, err = s.Write(ctx, "", "ns", "proj", "after.md", "after\n", nil)
	require.NoError(t, err)
	began = time.Now()
	require.True(t, s.WaitForWAL(walDrainCeilingSweep), "the write did not land")
	t.Logf("the write landed within %v", time.Since(began))
	got, err := s.ReadFile("ns", "proj", "seed00000.md")
	require.NoError(t, err)
	assert.Equal(t, "x\n", got)
	listed, _, err := s.ListFiles("ns", "proj", "")
	require.NoError(t, err)
	assert.Len(t, listed, files+2)
	began = time.Now()
	require.NoError(t, s.RenameProject(ctx, "ns", "proj", "renamed"))
	require.NoError(t, s.DeleteProject(ctx, "ns", "renamed"))
	t.Logf("renamed and deleted within %v", time.Since(began))
	assert.True(t, errors.Is(s.DeleteProject(ctx, "ns", "renamed"), ErrNoSuchProject))
}

// commitAsTheyAre commits the files of a project's flat working tree in one commit, through the
// store's own way of moving HEAD.
func commitAsTheyAre(t *testing.T, project string) {
	t.Helper()
	r, err := git.PlainOpen(project)
	require.NoError(t, err)
	ref, err := r.Head()
	require.NoError(t, err)
	entries, err := os.ReadDir(project) // sorted by name, as a tree's entries are
	require.NoError(t, err)
	tree := &object.Tree{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(project, e.Name()))
		require.NoError(t, err)
		blob, err := storeBlob(r, content)
		require.NoError(t, err)
		tree.Entries = append(tree.Entries, object.TreeEntry{Name: e.Name(), Mode: filemode.Regular, Hash: blob})
	}
	stored := func(o interface {
		Encode(plumbing.EncodedObject) error
	}) plumbing.Hash {
		encoded := r.Storer.NewEncodedObject()
		require.NoError(t, o.Encode(encoded))
		h, err := r.Storer.SetEncodedObject(encoded)
		require.NoError(t, err)
		return h
	}
	by := object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	commit := &object.Commit{Author: by, Committer: by, Message: "seed", TreeHash: stored(tree), ParentHashes: []plumbing.Hash{ref.Hash()}}
	require.NoError(t, advanceHead(project, r, stored(commit)))
}

// A ranker that never answers a search, while writes arrive at the project being searched,
// one of them large enough that the index file must grow.
func TestWorstCase_ARankerThatNeverAnswersWhileWritesArrive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ARankerThatNeverAnswersWhileWritesArrive")()
	f := newPassFixture(t)
	f.s.SetIndexBusyBound(answerBound)
	const dims = 10
	f.s.SetVectorConfig(&VectorIndexConfig{Embedder: &scriptedEmbedder{dims: dims, vec: map[string][]float64{
		pinRedundantQuery: pinConeVec(dims, 1, 1),
	}}, Model: "test-model", Dimensions: dims})
	st, err := f.s.vectorFor("ns", "big")
	require.NoError(t, err)
	for i := 0; i < 8; i++ {
		p := fmt.Sprintf("passage%d.md", i)
		f.write("ns/big", p, fmt.Sprintf("passage number %d, wholly its own", i))
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(dims, 2+i, 0.95-0.05*float64(i)))}))
	}
	f.s.concludeVectorPass("ns", "big", 0, 0)
	require.True(t, f.s.WaitForWAL(walDrainCeilingSweep))
	asked, release := make(chan struct{}, 1), make(chan struct{})
	f.s.SetRerankJudge(search.Sending(judgeFunc(func(ctx context.Context, _ string, passages []string) ([]float64, error) {
		select {
		case asked <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return make([]float64, len(passages)), nil
	})))
	searched := make(chan error, 1)
	go func() {
		_, err := f.s.SearchFilesHybrid(context.Background(), "ns", "big", pinRedundantQuery, "content", 10, "", "")
		searched <- err
	}()
	select {
	case <-asked:
	case err := <-searched:
		t.Fatalf("the search ended without asking the ranker (err %v)", err)
	}
	var large strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprint(&large, bigDoc(900+i, 3000))
	}
	calls := append(theCalls(), writing("write a document the index must grow for", "large.md", large.String()))
	answeredWhile(t, f, "ns/big", calls, func() { close(release) })
	assert.NoError(t, finishes(t, searched, "the search did not finish after the ranker answered"))
}

// A file of several megabytes, of many sections, being embedded by an embedder that has not
// answered: it is read, and other files are written; once answered the project is complete.
func TestWorstCase_ALargeFileBeingEmbedded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWorstCase_ALargeFileBeingEmbedded")()
	s, d, _ := dispatchStore(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)
	large := sectionedDoc("large", 30000)
	require.Greater(t, len(large), 3<<20)
	_, err := s.Write(context.Background(), "", "ns", "proj", "large.md", large, nil)
	require.NoError(t, err)
	select {
	case <-d.submitted:
	case <-time.After(passAbandoned): // DERIVED: ends a run in which the file is never handed in.
		t.Fatal("the large file was never handed to the embedder")
	}
	t.Logf("%d bytes, handed in as %d texts in the first request", len(large), len(d.snapshot()[0].texts))
	done := make(chan error, 1)
	go func() {
		_, err := s.Write(context.Background(), "", "ns", "proj", "small.md", "small\n", nil)
		if err == nil {
			var got string
			if got, err = s.ReadFile("ns", "proj", "large.md"); err == nil && got != large {
				err = errors.New("the large file read back differently")
			}
		}
		done <- err
	}()
	assert.True(t, answersWhileHeld(t, done), "a write and a read had no answer while the embedder held the large file")

	released := map[*heldRequest]bool{}
	comes(t, func() bool {
		for len(d.submitted) > 0 { // the stand-in counts hand-ins into a bounded channel
			<-d.submitted
		}
		for _, r := range d.snapshot() {
			if !released[r] {
				released[r] = true
				close(r.release)
			}
		}
		st := s.vectorForRead("ns", "proj")
		if st == nil {
			return false
		}
		paths, err := st.FilePaths()
		return err == nil && len(paths) == 2
	}, "the files were never indexed after the embedder answered")
}
