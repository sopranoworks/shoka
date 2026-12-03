package storage

// Every pass the server runs over many files, documents or projects, held in the middle of its
// work in the state where it has the most of it, while calls arrive in the project it is working
// on and in another one. A call is answered while the pass is held: it waits for no more than the
// one item it touches. No lock or exclusion held across a scan, a comparison or a rebuild can
// pass this, whichever code takes it.
//
// The verdict does not rest on how long anything takes. A held pass does not progress, so a call
// that needs it to progress has no answer however long it is given; passHang only ends the
// looking. The durations are logged beside each other for the reader.
//
// A new pass is added to passCases in the commit that adds it.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/sopranoworks/shoka/internal/storage/catalog"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// passItems is how many items each pass has to do: its full work is that many where a call
	// touches one. A pass is held at the middle one, with items behind it and ahead of it.
	passItems = 64
	passHalf  = passItems / 2
	// DERIVED: not a tolerance on any duration. A call that has not answered by now is taken to
	// be waiting for the held pass; it is far above what one call on these files can take, and
	// the pass is released only after it.
	passHang = 10 * time.Second
	// DERIVED: ends a run in which something never returns even once the pass is released.
	passAbandoned = 2 * time.Minute
)

// passFixture is a store with several projects: ns/big, the one most passes work on, ns/beside
// in the same namespace, and other/small in another.
type passFixture struct {
	t   *testing.T
	s   *FSGitStorage
	dir string
}

func (f *passFixture) project(key string) string {
	return filepath.Join(f.dir, filepath.FromSlash(key))
}

func (f *passFixture) write(key, path, content string) {
	f.t.Helper()
	ns, proj, _ := strings.Cut(key, "/")
	_, err := f.s.Write(context.Background(), "", ns, proj, path, content, nil)
	require.NoError(f.t, err)
}

// targets are the files the calls work on. Their names sort after the numbered items, so a pass
// that goes in name order has not reached them when it is held.
func (f *passFixture) targets(key string) {
	f.t.Helper()
	f.write(key, "z-write.md", "before\n")
	f.write(key, "z-patch.md", "keep OLD here\n")
	f.write(key, "z-move.md", "moving\n")
	f.write(key, "z-delete.md", "going\n")
	f.write(key, "z-read.md", "read me\n")
}

// numbered writes passItems files <prefix>00.md … into a project.
func (f *passFixture) numbered(key, prefix, tail string) {
	f.t.Helper()
	for i := 0; i < passItems; i++ {
		f.write(key, fmt.Sprintf("%s%02d.md", prefix, i), bigDoc(i, 50)+tail)
	}
}

func newPassFixture(t *testing.T) *passFixture {
	t.Helper()
	s, dir := newStore(t, Options{})
	f := &passFixture{t: t, s: s, dir: dir}
	for _, key := range []string{"ns/big", "ns/beside", "other/small"} {
		ns, proj, _ := strings.Cut(key, "/")
		require.NoError(t, s.CreateProject(ns, proj))
		f.targets(key)
	}
	f.numbered("ns/big", "f", "")
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	return f
}

// passCall is one call made while a pass is held, and what it must have left once it answered.
type passCall struct {
	name string
	run  func(s *FSGitStorage, ns, proj string) error
	// left maps each path the call decides to its content afterwards; "" means gone.
	left map[string]string
}

func writing(name, path, content string) passCall {
	return passCall{name: name, left: map[string]string{path: content},
		run: func(s *FSGitStorage, ns, proj string) error {
			_, err := s.Write(context.Background(), "", ns, proj, path, content, nil)
			return err
		}}
}

func theCalls() []passCall {
	ctx := context.Background()
	return []passCall{
		writing("write a new file", "new.md", "new\n"),
		writing("write", "z-write.md", "written\n"),
		{name: "patch", left: map[string]string{"z-patch.md": "keep NEW here\n"},
			run: func(s *FSGitStorage, ns, proj string) error {
				_, err := s.PatchFile(ctx, "", ns, proj, "z-patch.md", "OLD", "NEW", nil)
				return err
			}},
		{name: "move", left: map[string]string{"z-move.md": "", "z-moved.md": "moving\n"},
			run: func(s *FSGitStorage, ns, proj string) error {
				_, _, err := s.Move(ctx, "", ns, proj, "z-move.md", "z-moved.md", nil)
				return err
			}},
		{name: "delete", left: map[string]string{"z-delete.md": ""},
			run: func(s *FSGitStorage, ns, proj string) error {
				return s.Delete(ctx, "", ns, proj, "z-delete.md", nil)
			}},
		{name: "read",
			run: func(s *FSGitStorage, ns, proj string) error {
				content, _, err := s.ReadFileWithETag(ns, proj, "z-read.md")
				if err == nil && content != "read me\n" {
					return fmt.Errorf("read %q", content)
				}
				return err
			}},
	}
}

type passCase struct {
	name  string
	stage string // the seam the pass is held at
	at    int    // which arrival there; 0 means passHalf
	// arrange puts the pass's subject in its worst state and returns the pass.
	arrange func(f *passFixture) (pass func())
	// worked is the project the pass is working on when it is held; "" means ns/big.
	worked string
	// anyProject holds the pass at the stage whichever project the seam names.
	anyProject bool
	// halted is the refusal calls on the worked project may get: the project is not writable
	// while this pass has it.
	halted error
	// more are calls on the worked project that this pass's own shape calls for.
	more []passCall
	// open names the open defect a case fails on today. It is logged beside the failure; the
	// case is run and judged like any other.
	open string
	// backlog says arrange leaves the write-ahead log full of work for the pass.
	backlog bool
}

// staleCatalog leaves every entry of a project's catalog disagreeing with a tree that matches
// HEAD: the drift check compares every file, finds every one differing, and corrects it.
func staleCatalog(f *passFixture) {
	cat, err := f.s.catalogFor("ns", "big")
	require.NoError(f.t, err)
	paths, _, err := workingTreeContentHashes(f.project("ns/big"))
	require.NoError(f.t, err)
	for p := range paths {
		require.NoError(f.t, cat.PutFile(p, catalog.FileEntry{Etag: "stale"}))
	}
}

// unrecordedDrift leaves the catalog as a history moved without Shoka does: one entry stale, and
// the files it brought in not recorded at all.
func unrecordedDrift(f *passFixture) func() {
	cat, err := f.s.catalogFor("ns", "big")
	require.NoError(f.t, err)
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, cat.DeleteFile(fmt.Sprintf("f%02d.md", i)))
	}
	require.NoError(f.t, cat.PutFile("z-read.md", catalog.FileEntry{Etag: "stale"}))
	return driftOf(f)
}

func driftOf(f *passFixture) func() { return func() { _, _ = f.s.DetectDrift("ns", "big") } }

func staleDrift(f *passFixture) func() { staleCatalog(f); return driftOf(f) }

func unreadableCatalog(f *passFixture) func() {
	f.s.evictProjectHandles("ns", "big")
	require.NoError(f.t, os.WriteFile(f.s.catalogPath("ns", "big"), []byte(strings.Repeat("not a database ", 1000)), 0o600))
	return driftOf(f)
}

func noIndex(f *passFixture) {
	evictIndexHandle(f.s, "ns", "big")
	f.s.removeIndexFile("ns", "big")
}

func indexSweepOf(f *passFixture) func() { return func() { f.s.reconcileIndex("ns", "big") } }

func absentIndex(f *passFixture) func() { noIndex(f); return indexSweepOf(f) }

func indexOfGoneFiles(f *passFixture) func() {
	ix, err := f.s.indexFor("ns", "big")
	require.NoError(f.t, err)
	for i := 0; i < passItems; i++ {
		rel := fmt.Sprintf("gone%02d.md", i)
		require.NoError(f.t, ix.PutRecord(rel, index.IndexRecord{Etag: "gone"}, lexicalDoc(rel, []byte("gone"), recency.Unlanded())))
	}
	return indexSweepOf(f)
}

// noCommitTimes rebuilds the catalog, which drops the record of when each path last landed: the
// next reader of it walks the whole history.
func noCommitTimes(f *passFixture) { require.NoError(f.t, f.s.rebuildAndRegister("ns", "big")) }

func strays(f *passFixture) func() {
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, os.WriteFile(filepath.Join(f.project("ns/big"), fmt.Sprintf("s%02d.md", i)), []byte("stray\n"), 0o644))
	}
	return func() { f.s.sweepProject("ns", "big") }
}

func emptyDirs(f *passFixture) func() {
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, os.Mkdir(filepath.Join(f.project("ns/big"), fmt.Sprintf("d%02d", i)), 0o755))
	}
	return func() { f.s.sweepProject("ns", "big") }
}

func vectorsOn(f *passFixture, model string) *VectorIndexConfig {
	cfg := &VectorIndexConfig{Embedder: newFakeEmbedder(4), Model: model, Dimensions: 4}
	f.s.SetVectorConfig(cfg)
	return cfg
}

func vectorSweepOf(f *passFixture) func() {
	return func() { f.s.reconcileProjectVectors(context.Background(), "ns", "big") }
}

func noVectors(f *passFixture) func() { vectorsOn(f, "one"); return vectorSweepOf(f) }

func vectorsOfAnotherModel(f *passFixture) func() {
	vectorsOn(f, "one")
	vectorSweepOf(f)()
	vectorsOn(f, "two")
	return vectorSweepOf(f)
}

func vectorsOfGoneFiles(f *passFixture) func() {
	f.numbered("ns/big", "g", "")
	cfg := vectorsOn(f, "one")
	vectorSweepOf(f)()
	f.s.SetVectorConfig(nil) // so the deletes leave the vectors where they are
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, f.s.Delete(context.Background(), "", "ns", "big", fmt.Sprintf("g%02d.md", i), nil))
	}
	again := *cfg
	f.s.SetVectorConfig(&again)
	return vectorSweepOf(f)
}

func walBacklog(f *passFixture) func() {
	gate := make(chan struct{})
	hold := func(e wal.Entry) {
		if e.Namespace == "ns" && e.Project == "big" {
			<-gate
			f.s.step("wal.commit", e.Namespace, e.Project, e.Path)
		}
	}
	f.s.holdCommit.Store(&hold)
	f.numbered("ns/big", "w", "backlog\n")
	return func() {
		close(gate)
		f.s.WaitForWAL(passAbandoned)
	}
}

func leftoverDirs(f *passFixture) func() {
	for i := 0; i < passItems; i++ {
		d := f.project(fmt.Sprintf("ns/left%02d", i))
		require.NoError(f.t, os.MkdirAll(d, 0o755))
		require.NoError(f.t, os.WriteFile(filepath.Join(d, "a.md"), []byte("left\n"), 0o644))
	}
	_, leftovers := f.s.discoverProjects()
	require.Len(f.t, leftovers, passItems)
	return func() { f.s.relocateLeftovers(leftovers, time.Now()) }
}

func referrers(f *passFixture) func() {
	f.write("ns/big", "target.md", "target\n")
	f.numbered("ns/big", "r", "\n[t](target.md)\n")
	_, _, err := f.s.Move(context.Background(), "", "ns", "big", "target.md", "elsewhere.md", nil)
	require.NoError(f.t, err)
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
	noIndex(f) // the referrers are then found by reading every file
	return func() { f.s.fixLinks(context.Background(), "ns", "big", "target.md", "elsewhere.md") }
}

func unmanagedNamespace(f *passFixture) func() {
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, f.s.CreateProject("adopt", fmt.Sprintf("p%02d", i)))
	}
	f.targets("adopt/p60")
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
	require.NoError(f.t, f.s.nsReg.RemoveNamespace("adopt"))
	return func() { _, _ = f.s.AdoptForeign("adopt", "") }
}

// handEdited changes every numbered file behind Shoka's back and lets the drift check halt the
// project, which is the state both recoveries have the most to do in.
func handEdited(f *passFixture) {
	for i := 0; i < passItems; i++ {
		require.NoError(f.t, os.WriteFile(filepath.Join(f.project("ns/big"), fmt.Sprintf("f%02d.md", i)), []byte("by hand\n"), 0o644))
	}
	sum, err := f.s.DetectDrift("ns", "big")
	require.NoError(f.t, err)
	require.Equal(f.t, StateCorrupted, sum.State)
}

func adoptRecovery(f *passFixture) func() {
	handEdited(f)
	return func() { _, _ = f.s.RepairTrackedChanges(context.Background(), "ns", "big") }
}

func restoreRecovery(f *passFixture) func() {
	handEdited(f)
	return func() { _ = f.s.RestoreToLatest(context.Background(), "ns", "big") }
}

const (
	openSettle        = "settling a repaired index holds its write transaction over every document"
	openBackfillLock  = "an index repair holds a document's lock across a walk of the whole history"
	openStrayMove     = "a lost+found sweep moves away a file written after it listed the strays"
	openDeletedRepair = "a deleted-log repair writes over a delete recorded while it walked"
)

func passCases() []passCase {
	sweptDocument := []passCall{writing("write the document being repaired", "f00.md", "rewritten\n")}
	return []passCase{
		{name: "drift check, every catalog entry stale: comparing", stage: "drift.verify", arrange: staleDrift},
		{name: "drift check, a history that moved and brought files: adopting them", stage: "drift.adopt", arrange: unrecordedDrift},
		{name: "drift check, every catalog entry stale: walking the tree", stage: "drift.walk", arrange: staleDrift},
		{name: "drift check, catalog unreadable: rebuilding", stage: "catalog.rebuild", arrange: unreadableCatalog},
		{name: "namespace health, every catalog entry stale", stage: "drift.verify",
			arrange: func(f *passFixture) func() { staleCatalog(f); return func() { f.s.CheckNamespaceHealth("ns") } }},
		{name: "index sweep, index absent: documents", stage: "index.document", arrange: absentIndex},
		{name: "index sweep, index absent: settling", open: openSettle, stage: "index.settle", arrange: absentIndex},
		{name: "index sweep, index full of files that are gone", stage: "index.removal", arrange: indexOfGoneFiles},
		{name: "index sweep, no record of when anything landed", open: openBackfillLock, stage: "committimes.commit", more: sweptDocument,
			arrange: func(f *passFixture) func() { noCommitTimes(f); return absentIndex(f) }},
		{name: "commit-times backfill for a search", stage: "committimes.commit",
			arrange: func(f *passFixture) func() {
				noCommitTimes(f)
				return func() { _, _ = f.s.LastCommitTimes("ns", "big", []string{"f00.md"}) }
			}},
		{name: "lost+found sweep, every file a stray", open: openStrayMove, stage: "lostfound.file", arrange: strays,
			more: []passCall{writing("write over a stray the sweep has listed", "s60.md", "claimed\n")}},
		{name: "lost+found sweep, empty directories", stage: "lostfound.dir", arrange: emptyDirs,
			more: []passCall{writing("write into a directory about to be reaped", "d60/new.md", "kept\n")}},
		{name: "vector sweep, every vector missing", stage: "vector.file", arrange: noVectors},
		{name: "vector sweep, rebuild for another model", stage: "vector.file", arrange: vectorsOfAnotherModel},
		{name: "vector sweep, pruning files that are gone", stage: "vector.prune", arrange: vectorsOfGoneFiles},
		{name: "write-ahead log drain, backlog", stage: "wal.commit", arrange: walBacklog, backlog: true},
		{name: "leftover relocation at start", stage: "leftover.relocate", anyProject: true, arrange: leftoverDirs},
		{name: "fix_links: finding referrers", stage: "fixlinks.scan", arrange: referrers},
		{name: "fix_links: rewriting referrers", stage: "fixlinks.referrer", arrange: referrers,
			more: []passCall{writing("write a referrer about to be rewritten", "r60.md", "mine\n")}},
		{name: "snapshot of a project", stage: "snapshot.entry",
			arrange: func(f *passFixture) func() {
				return func() { _ = f.s.SnapshotProject(context.Background(), "ns", "big", io.Discard) }
			}},
		{name: "deleted-log repair", open: openDeletedRepair, stage: "deletedlog.commit", at: 25,
			arrange: func(f *passFixture) func() {
				f.s.removeDeletedLogFile("ns", "big")
				return func() { _, _ = f.s.ListDeleted("ns", "big") }
			}},
		{name: "adoption of a namespace", stage: "adopt.project", anyProject: true, worked: "adopt/p60", arrange: unmanagedNamespace},
		{name: "recovery adopting every file: reading changes", stage: "recover.adopt", halted: ErrProjectCorrupted, arrange: adoptRecovery},
		{name: "recovery adopting every file: rebuilding", stage: "catalog.rebuild", halted: ErrProjectCorrupted, arrange: adoptRecovery},
		{name: "recovery restoring every file", stage: "recover.restore", halted: ErrProjectCorrupted, arrange: restoreRecovery},
	}
}

type answer struct {
	call    passCall
	key     string
	after   time.Duration
	err     error
	waiting bool // no answer while the pass was held
	result  chan answered
}

type answered struct {
	after time.Duration
	err   error
}

// ask makes the calls on a project all at once and gives them passHang to answer.
func (f *passFixture) ask(key string, calls []passCall) []*answer {
	ns, proj, _ := strings.Cut(key, "/")
	out := make([]*answer, 0, len(calls))
	for _, c := range calls {
		a := &answer{call: c, key: key, result: make(chan answered, 1)}
		out = append(out, a)
		go func(c passCall) {
			t0 := time.Now()
			err := c.run(f.s, ns, proj)
			a.result <- answered{time.Since(t0), err}
		}(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), passHang)
	defer cancel()
	for _, a := range out {
		select {
		case r := <-a.result:
			a.after, a.err = r.after, r.err
			continue
		default:
		}
		select {
		case r := <-a.result:
			a.after, a.err = r.after, r.err
		case <-ctx.Done():
			a.waiting = true
		}
	}
	return out
}

func anyWaiting(answers []*answer) bool {
	for _, a := range answers {
		if a.waiting {
			return true
		}
	}
	return false
}

// waitingStacks is where each call still unanswered is, so that a red names what it waits for.
func waitingStacks() string {
	buf := make([]byte, 1<<22)
	var out []string
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "(*passFixture).ask.") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}

// headContent is what the repository's HEAD holds for a path.
func headContent(t *testing.T, project, path string) (string, bool) {
	t.Helper()
	r, err := git.PlainOpen(project)
	require.NoError(t, err)
	ref, err := r.Head()
	require.NoError(t, err)
	commit, err := r.CommitObject(ref.Hash())
	require.NoError(t, err)
	file, err := commit.File(path)
	if err != nil {
		return "", false
	}
	content, err := file.Contents()
	require.NoError(t, err)
	return content, true
}

// kept asserts that what an answered call did is still there: on disk, in the catalog, in the
// repository, and for a delete in the deleted-log.
func (f *passFixture) kept(a *answer) {
	t := f.t
	t.Helper()
	ns, proj, _ := strings.Cut(a.key, "/")
	project := f.project(a.key)
	cat := f.s.catalogForRead(ns, proj)
	for path, want := range a.call.left {
		label := a.key + " " + a.call.name + ": " + path
		disk, derr := os.ReadFile(filepath.Join(project, filepath.FromSlash(path)))
		head, inHead := headContent(t, project, path)
		inCatalog := false
		if cat != nil {
			inCatalog, _ = cat.HasFile(path)
		}
		if want == "" {
			assert.True(t, errors.Is(derr, fs.ErrNotExist), "%s: on disk again", label)
			assert.False(t, inHead, "%s: in HEAD again", label)
			assert.False(t, inCatalog, "%s: in the catalog again", label)
		} else {
			assert.Equal(t, want, string(disk), "%s: on disk (%v)", label, derr)
			assert.Equal(t, want, head, "%s: in HEAD", label)
			assert.True(t, inCatalog, "%s: not in the catalog", label)
		}
	}
	if a.call.name == "delete" {
		deleted, err := f.s.ListDeleted(ns, proj)
		require.NoError(t, err)
		var paths []string
		for _, d := range deleted {
			paths = append(paths, d.Path)
		}
		assert.Contains(t, paths, "z-delete.md", "%s: the deleted-log lost the delete", a.key)
	}
}

func TestBackgroundPasses_ACallIsAnsweredWhileEveryPassIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_ACallIsAnsweredWhileEveryPassIsHeld")()
	for _, c := range passCases() {
		t.Run(c.name, func(t *testing.T) { holdPass(t, c) })
	}
}

func holdPass(t *testing.T, c passCase) {
	f := newPassFixture(t)
	s := f.s
	pass := c.arrange(f)
	if !c.backlog {
		require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	}
	worked, at := c.worked, c.at
	if worked == "" {
		worked = "ns/big"
	}
	if at == 0 {
		at = passHalf
	}
	violations := s.catInvariantViolations.Load()

	reached, release := make(chan string, 1), make(chan struct{})
	var arrivals atomic.Int64
	hook := func(stage, ns, proj, item string) {
		if stage != c.stage || !(c.anyProject || ns == "" || ns+"/"+proj == worked) {
			return
		}
		if arrivals.Add(1) == int64(at) {
			reached <- item
			<-release
		}
	}
	s.passStep.Store(&hook)

	started := time.Now()
	done := make(chan time.Duration, 1)
	go func() {
		pass()
		done <- time.Since(started)
	}()
	var item string
	select {
	case item = <-reached:
	case <-done:
		t.Fatalf("the pass finished after %d arrivals at %s: it was never held", arrivals.Load(), c.stage)
	case <-time.After(passAbandoned):
		t.Fatalf("the pass reached %s %d times and no further", c.stage, arrivals.Load())
	}
	held := time.Now()

	// The other project first, so that nothing a call on the worked project holds can be what
	// keeps it waiting.
	answers := f.ask("other/small", theCalls())
	answers = append(answers, f.ask(worked, append(theCalls(), c.more...))...)
	// What the calls recorded is committed while the pass is still held, as it would be in a
	// server: a pass that goes on with what it read before must not undo it.
	if !c.backlog && !anyWaiting(answers) {
		assert.True(t, s.WaitForWAL(passHang), "the calls' commits did not land while the pass was held")
	}
	stateHeld := map[string]ProjectState{worked: s.State(splitProjectKeyLocal(worked)), "other/small": s.State("other", "small")}

	if anyWaiting(answers) {
		t.Logf("where the unanswered calls are:\n%s", waitingStacks())
	}

	close(release)
	holding := time.Since(held)
	var work time.Duration
	select {
	case total := <-done:
		work = total - holding
	case <-time.After(passAbandoned):
		t.Fatalf("the pass did not finish after its release")
	}
	for _, a := range answers {
		if !a.waiting {
			continue
		}
		select {
		case r := <-a.result:
			a.after, a.err = r.after, r.err
		case <-time.After(passAbandoned):
			t.Fatalf("%s %s never answered", a.key, a.call.name)
		}
	}

	if c.open != "" {
		t.Logf("open item: %s", c.open)
	}
	t.Logf("held at %s, arrival %d (%q); the pass's own work, the hold left out, took %v", c.stage, at, item, work)
	for _, a := range answers {
		refused := c.halted != nil && a.key == worked && errors.Is(a.err, c.halted)
		switch {
		case a.waiting:
			t.Errorf("%s %s: no answer while the pass was held; it answered after %v, once the pass was released (err %v)", a.key, a.call.name, a.after, a.err)
		case refused:
			t.Logf("%s %s: refused after %v: %v", a.key, a.call.name, a.after, a.err)
		case a.err != nil:
			t.Errorf("%s %s: %v (after %v)", a.key, a.call.name, a.err, a.after)
		default:
			t.Logf("%s %s: answered after %v", a.key, a.call.name, a.after)
		}
	}

	s.passStep.Store(nil)
	for key, st := range stateHeld {
		if !(c.halted != nil && key == worked) {
			assert.Equal(t, StateHealthy, st, "%s while the pass was held", key)
		}
	}
	for _, key := range []string{worked, "other/small"} {
		assert.Equal(t, StateHealthy, s.State(splitProjectKeyLocal(key)), "%s after the pass", key)
	}
	require.True(t, s.WaitForWAL(walDrainCeilingSweep), "the write-ahead log did not drain")
	for _, a := range answers {
		if a.err == nil {
			f.kept(a)
		}
	}
	for _, key := range []string{worked, "other/small"} {
		sum, err := s.DetectDrift(splitProjectKeyLocal(key))
		require.NoError(t, err)
		assert.Equal(t, StateHealthy, sum.State, "%s checked again: %+v", key, sum)
	}
	assert.Equal(t, violations, s.catInvariantViolations.Load(), "catalog invariant violations")
}
