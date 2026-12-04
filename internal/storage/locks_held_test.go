package storage

// Locks whose longest hold is longer than one item's work, held there while calls arrive. The
// construction, and the verdict, are those of passes_test.go: what is held does not go on, so a
// call that needs it to has no answer however long it is given.

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DERIVED: decides nothing. It is the index's busy bound, set only so the store is as the server
// has it, where one is always set; the write judged here is the one that has the turn.
const answerBound = 100 * time.Millisecond

// gone leaves a project with a deleted file, and answers the commit that deleted it.
func gone(f *passFixture, key, path string) string {
	ns, proj, _ := strings.Cut(key, "/")
	f.write(key, path, "was here\n")
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
	require.NoError(f.t, f.s.Delete(context.Background(), "", ns, proj, path, nil))
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
	history, err := f.s.GetHistory(ns, proj, path, 1)
	require.NoError(f.t, err)
	return history[0].Hash
}

func reviving(name, path, from string) passCall {
	return passCall{name: name, left: map[string]string{path: "was here\n"},
		run: func(s *FSGitStorage, ns, proj string) error {
			return s.ReviveFile(context.Background(), ns, proj, path, from, nil)
		}}
}

// deletedLogCalls are the calls that go to another project's deleted-file log.
func deletedLogCalls(f *passFixture) []passCall {
	from := gone(f, "other/small", "gone.md")
	return []passCall{
		{name: "list the deleted files", run: func(s *FSGitStorage, ns, proj string) error {
			_, err := s.ListDeleted(ns, proj)
			return err
		}},
		reviving("revive a deleted file", "gone.md", from),
	}
}

func storeLocks() []heldChange {
	return []heldChange{
		{name: "opening a project's index", stage: "index.open", calls: theCalls(),
			arrange: func(f *passFixture) func() error {
				f.s.evictProjectHandles("ns", "big")
				// And the other project's, so that its calls open one too.
				f.s.evictProjectHandles("other", "small")
				return func() error { _, err := f.s.indexFor("ns", "big"); return err }
			}},
		{name: "closing a project's index", stage: "index.close", calls: theCalls(),
			arrange: func(f *passFixture) func() error {
				_, err := f.s.indexFor("ns", "big")
				require.NoError(f.t, err)
				return func() error { f.s.evictProjectHandles("ns", "big"); return nil }
			}},
		{name: "opening a project's deleted-file log", stage: "deletedlog.open",
			prepare: deletedLogCalls,
			arrange: func(f *passFixture) func() error {
				gone(f, "ns/big", "was.md")
				f.s.evictProjectHandles("ns", "big")
				f.s.evictProjectHandles("other", "small")
				return func() error { _, err := f.s.deletedLogFor("ns", "big"); return err }
			}},
		{name: "closing a project's deleted-file log", stage: "deletedlog.close",
			prepare: deletedLogCalls,
			arrange: func(f *passFixture) func() error {
				gone(f, "ns/big", "was.md")
				_, err := f.s.deletedLogFor("ns", "big")
				require.NoError(f.t, err)
				return func() error { f.s.evictProjectHandles("ns", "big"); return nil }
			}},
		{name: "a deleted-file log being replaced after its rebuild", stage: "deletedlog.replace", asked: "ns/big",
			prepare: func(f *passFixture) []passCall {
				return []passCall{reviving("revive another deleted file of the project", "wanted.md", gone(f, "ns/big", "wanted.md"))}
			},
			arrange: func(f *passFixture) func() error {
				gone(f, "ns/big", "was.md")
				return func() error { return f.s.rebuildDeletedLog("ns", "big") }
			}},
	}
}

func TestBackgroundPasses_ACallIsAnsweredWhileAStoreLockIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_ACallIsAnsweredWhileAStoreLockIsHeld")()
	for _, c := range storeLocks() {
		t.Run(c.name, func(t *testing.T) { holdChange(t, c) })
	}
}

// goroutineIn reports whether some goroutine is inside every one of the named functions.
func goroutineIn(names ...string) bool {
	buf := make([]byte, 1<<22)
next:
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		for _, name := range names {
			if !strings.Contains(g, name) {
				continue next
			}
		}
		return true
	}
	return false
}

// searchHeld leaves a search of ns/big part way through its read of the index until the
// returned release is called.
func searchHeld(f *passFixture) (release func()) {
	f.write("ns/big", "needle.md", "needle in the index\n")
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
	ix, err := f.s.indexFor("ns", "big")
	require.NoError(f.t, err)
	held, resume, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for range ix.LexStream("needle", nil, "", "") {
			close(held)
			<-resume
			return
		}
	}()
	select {
	case <-held:
	case <-ended:
		f.t.Fatal("the search ended without yielding a document")
	}
	return func() { close(resume); <-ended }
}

// answeredWhile asks the calls and reports each that has no answer while the hold lasts; it
// then ends the hold and waits for them.
func answeredWhile(t *testing.T, f *passFixture, key string, calls []passCall, release func()) {
	t.Helper()
	answers := f.ask(key, calls)
	if anyWaiting(answers) {
		t.Logf("where the unanswered calls are:\n%s", waitingStacks())
	}
	release()
	for _, a := range answers {
		if !a.waiting {
			assert.NoError(t, a.err, a.call.name)
			continue
		}
		r := answeredAt(t, a)
		t.Errorf("%s: no answer while it was held; it answered after %v, once released (err %v)", a.call.name, r.after, r.err)
	}
}

// The input that makes a close longest: a search of the project reading its index. The close
// waits for the read, and what the close is made under, every other project waits for.
func TestBackgroundPasses_DeletingASearchedProjectDoesNotHoldOtherCalls(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_DeletingASearchedProjectDoesNotHoldOtherCalls")()
	f := newPassFixture(t)
	endSearch := searchHeld(f)
	deleted := make(chan error, 1)
	go func() { deleted <- f.s.DeleteProject(context.Background(), "ns", "big") }()
	comes(t, func() bool { return goroutineIn("go.etcd.io/bbolt.(*DB).Close", "(*FSGitStorage).evictProjectHandles") },
		"the delete never came to close the searched index")
	answeredWhile(t, f, "other/small", theCalls(), endSearch)
	assert.NoError(t, finishes(t, deleted, "the delete did not finish after the search ended"))
}

// The input that makes a write longest: a search of its project reading the index while what the
// write adds needs the index file's mapping to grow.
func TestBackgroundPasses_AWriteThatGrowsTheIndexDoesNotWaitForASearch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_AWriteThatGrowsTheIndexDoesNotWaitForASearch")()
	f := newPassFixture(t)
	// As the server sets it: a writer gives up its wait for the index's turn at a bound.
	f.s.SetIndexBusyBound(answerBound)
	endSearch := searchHeld(f)
	var large strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprint(&large, bigDoc(900+i, 3000))
	}
	answeredWhile(t, f, "ns/big", []passCall{writing("write a document the index must grow for", "large.md", large.String())}, endSearch)
}

// A change to a whole namespace waits behind a change to one of its projects, and while it
// waits no other project of the namespace is changed: the longest of that is the longest of
// the change it waits behind, here a delete waiting for a commit that has not landed.
func TestBackgroundPasses_AQueuedNamespaceChangeDoesNotHoldTheOtherProjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_AQueuedNamespaceChangeDoesNotHoldTheOtherProjects")()
	ctx := context.Background()
	f := newPassFixture(t)
	s := f.s
	// The held delete does not give up its wait for the commit while the calls are judged.
	s.commitBarrierBound = passAbandoned
	gate := heldCommit(f)
	deleted, renamed := make(chan error, 1), make(chan error, 1)
	go func() { deleted <- s.DeleteProject(ctx, "ns", "big") }()
	comes(t, func() bool { return s.barrierWaiting.Load() > 0 }, "the delete never came to wait for the commit")
	go func() { renamed <- s.RenameNamespace(ctx, "ns", "nt") }()
	comes(t, func() bool { return s.life.waiting.Load() > 0 }, "the rename never came to wait for the delete")
	answeredWhile(t, f, "ns/beside", []passCall{
		writing("write in another project", "z-write.md", "written\n"),
		{name: "create a project in the namespace",
			run: func(s *FSGitStorage, ns, _ string) error { return s.CreateProject(ns, "new") }},
		{name: "delete another project of the namespace",
			run: func(s *FSGitStorage, ns, proj string) error { return s.DeleteProject(ctx, ns, proj) }},
	}, func() { close(gate) })
	assert.NoError(t, finishes(t, deleted, "the delete did not finish after the commit landed"))
	assert.NoError(t, finishes(t, renamed, "the rename did not finish after the delete"))
}

// What is deleted and revived while a rebuild's new set is being written is in the set that
// takes the log's place.
func TestDeletedLogRebuild_WhatLandsWhileTheNewSetIsWrittenIsKept(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeletedLogRebuild_WhatLandsWhileTheNewSetIsWrittenIsKept")()
	f := newPassFixture(t)
	from := gone(f, "ns/big", "revived.md")
	gone(f, "ns/big", "stays.md")
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func(stage, ns, proj, _ string) {
		if stage == "deletedlog.replace" && ns == "ns" && proj == "big" {
			once.Do(func() { close(reached); <-release })
		}
	}
	f.s.passStep.Store(&hook)
	done := make(chan error, 1)
	go func() { done <- f.s.rebuildDeletedLog("ns", "big") }()
	reaches(t, reached, "the rebuild was never held")
	require.NoError(t, f.s.ReviveFile(context.Background(), "ns", "big", "revived.md", from, nil))
	gone(f, "ns/big", "since.md")
	close(release)
	require.NoError(t, finishes(t, done, "the rebuild did not finish"))

	listed, err := f.s.ListDeleted("ns", "big")
	require.NoError(t, err)
	var paths []string
	for _, d := range listed {
		paths = append(paths, d.Path)
	}
	assert.ElementsMatch(t, []string{"stays.md", "since.md"}, paths)
}
