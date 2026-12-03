package storage

// Work on one project or namespace that takes as long as what it works on is held in its middle,
// while calls arrive that concern something else: they are answered. The construction, and the
// verdict, are those of passes_test.go: a held change does not progress, so a call that needs it
// to progress has no answer however long it is given.

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lifecycleElsewhere are creates, a rename, a move and a delete of things the held change does not
// concern. Each is made once.
func lifecycleElsewhere() []passCall {
	ctx := context.Background()
	return []passCall{
		{name: "create a project elsewhere", run: func(s *FSGitStorage, _, _ string) error { return s.CreateProject("else", "new") }},
		{name: "create a namespace", run: func(s *FSGitStorage, _, _ string) error { _, err := s.CreateNamespace("fresh"); return err }},
		{name: "rename a project elsewhere", run: func(s *FSGitStorage, _, _ string) error { return s.RenameProject(ctx, "else", "ren", "renamed") }},
		{name: "move a project elsewhere", run: func(s *FSGitStorage, _, _ string) error { return s.MoveProject(ctx, "else", "mov", "third") }},
		{name: "delete a project elsewhere", run: func(s *FSGitStorage, _, _ string) error { return s.DeleteProject(ctx, "else", "del") }},
	}
}

func elsewhere(f *passFixture) {
	for _, p := range []string{"ren", "mov", "del"} {
		require.NoError(f.t, f.s.CreateProject("else", p))
	}
	_, err := f.s.CreateNamespace("third")
	require.NoError(f.t, err)
	require.True(f.t, f.s.WaitForWAL(walDrainCeilingSweep))
}

type heldChange struct {
	name  string
	stage string // the seam the change is held at; "" where it is held by a commit that has not landed
	// arrange returns the change to be held.
	arrange func(f *passFixture) (change func() error)
	worked  string // the project the seam names; "" means ns/big
	calls   []passCall
	// prepare, where set, is run before arrange and gives the calls.
	prepare func(f *passFixture) []passCall
	asked   string // the project the calls are made on; "" means other/small
}

// of is a change that needs nothing arranged beyond the fixture.
func of(change func(s *FSGitStorage) error) func(f *passFixture) func() error {
	return func(f *passFixture) func() error { return func() error { return change(f.s) } }
}

// heldCommit leaves ns/big with an answered write whose commit does not land until the returned
// gate is closed.
func heldCommit(f *passFixture) chan struct{} {
	gate := make(chan struct{})
	hold := func(e wal.Entry) {
		if e.Namespace == "ns" && e.Project == "big" {
			<-gate
		}
	}
	f.s.holdCommit.Store(&hold)
	f.write("ns/big", "late.md", "answered\n")
	return gate
}

// reaches waits for a seam to be reached, or gives up on the run.
func reaches(t *testing.T, reached <-chan struct{}, otherwise string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), passAbandoned)
	defer cancel()
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal(otherwise)
	}
}

// comes waits for a state that is announced by nothing, or gives up on the run.
func comes(t *testing.T, state func() bool, otherwise string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), passAbandoned)
	defer cancel()
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	for !state() {
		select {
		case <-ctx.Done():
			t.Fatal(otherwise)
		case <-look.C:
		}
	}
}

// finishes takes what a released change said, or gives up on the run.
func finishes(t *testing.T, done <-chan error, otherwise string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), passAbandoned)
	defer cancel()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal(otherwise)
		return nil
	}
}

// answeredAt takes the answer of a call that had none while something was held.
func answeredAt(t *testing.T, a *answer) answered {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), passAbandoned)
	defer cancel()
	select {
	case r := <-a.result:
		return r
	case <-ctx.Done():
		t.Fatalf("%s never answered", a.call.name)
		return answered{}
	}
}

func heldChanges() []heldChange {
	ctx := context.Background()
	waits := func(name string, change func(s *FSGitStorage) error) heldChange {
		return heldChange{name: name + " waiting for its project's commits", arrange: of(change), calls: lifecycleElsewhere()}
	}
	return []heldChange{
		waits("delete_project", func(s *FSGitStorage) error { return s.DeleteProject(ctx, "ns", "big") }),
		waits("move_project", func(s *FSGitStorage) error { return s.MoveProject(ctx, "ns", "big", "other") }),
		waits("rename_project", func(s *FSGitStorage) error { return s.RenameProject(ctx, "ns", "big", "bigger") }),
		waits("rename_namespace", func(s *FSGitStorage) error { return s.RenameNamespace(ctx, "ns", "nt") }),
		{name: "delete_project removing the tree", stage: "delete.tree", calls: lifecycleElsewhere(),
			arrange: of(func(s *FSGitStorage) error { return s.DeleteProject(ctx, "ns", "big") })},
		{name: "rename_namespace going over its projects", stage: "rename.project", worked: "ns/", calls: lifecycleElsewhere(),
			arrange: of(func(s *FSGitStorage) error { return s.RenameNamespace(ctx, "ns", "nt") })},
		{name: "adoption of a namespace", stage: "adopt.project", worked: "adopt/", calls: lifecycleElsewhere(),
			arrange: func(f *passFixture) func() error {
				adopt := unmanagedNamespace(f)
				return func() error { adopt(); return nil }
			}},
		{name: "adoption of a namespace, a project made in it", stage: "adopt.project", worked: "adopt/",
			calls: []passCall{{name: "create a project in the namespace being adopted",
				run: func(s *FSGitStorage, _, _ string) error { return s.CreateProject("adopt", "late") }}},
			arrange: func(f *passFixture) func() error {
				adopt := unmanagedNamespace(f)
				return func() error { adopt(); return nil }
			}},
		{name: "discarding the vector stores", stage: "vector.discard",
			calls: []passCall{{name: "open another project's vector store", run: func(s *FSGitStorage, ns, proj string) error {
				s.VectorUnindexed(ns, proj)
				_, err := s.vectorFor(ns, proj)
				return err
			}}},
			arrange: func(f *passFixture) func() error {
				vectorsOn(f, "one")
				for _, key := range []string{"ns/big", "ns/beside", "other/small"} {
					ns, proj, _ := strings.Cut(key, "/")
					_, err := f.s.vectorFor(ns, proj)
					require.NoError(f.t, err)
				}
				return func() error { f.s.discardAllVectorStores(); return nil }
			}},
		{name: "opening a catalog", stage: "catalog.open", calls: theCalls(),
			arrange: func(f *passFixture) func() error {
				f.s.evictProjectHandles("ns", "big")
				f.s.evictProjectHandles("other", "small")
				return func() error { _, err := f.s.catalogFor("ns", "big"); return err }
			}},
	}
}

func TestBackgroundPasses_ACallElsewhereIsAnsweredWhileAChangeIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_ACallElsewhereIsAnsweredWhileAChangeIsHeld")()
	for _, c := range heldChanges() {
		t.Run(c.name, func(t *testing.T) { holdChange(t, c) })
	}
}

func holdChange(t *testing.T, c heldChange) {
	f := newPassFixture(t)
	s := f.s
	elsewhere(f)
	calls, asked := c.calls, c.asked
	if c.prepare != nil {
		calls = c.prepare(f)
	}
	if asked == "" {
		asked = "other/small"
	}
	change := c.arrange(f)
	worked := c.worked
	if worked == "" {
		worked = "ns/big"
	}

	reached, release := make(chan struct{}), make(chan struct{})
	once := make(chan struct{}, 1)
	once <- struct{}{}
	hold := func() {
		select {
		case <-once:
			close(reached)
			<-release
		default:
		}
	}
	done := make(chan error, 1)
	if c.stage != "" {
		hook := func(stage, ns, proj, _ string) {
			if stage == c.stage && strings.HasPrefix(ns+"/"+proj, worked) {
				hold()
			}
		}
		s.passStep.Store(&hook)
		go func() { done <- change() }()
		reaches(t, reached, "the change was never held at "+c.stage)
	} else {
		// A commit of ns/big's is held, and the change waits for it.
		gate := heldCommit(f)
		go func() { done <- change() }()
		comes(t, func() bool { return s.barrierWaiting.Load() > 0 }, "the change never came to wait for the commit")
		go func() { <-release; close(gate) }()
	}

	answers := f.ask(asked, calls)
	if anyWaiting(answers) {
		t.Logf("where the unanswered calls are:\n%s", waitingStacks())
	}
	close(release)
	assert.NoError(t, finishes(t, done, "the change did not finish after its release"), "the held change")
	for _, a := range answers {
		if !a.waiting {
			if a.err != nil {
				t.Errorf("%s: %v (after %v)", a.call.name, a.err, a.after)
			} else {
				t.Logf("%s: answered after %v", a.call.name, a.after)
			}
			continue
		}
		r := answeredAt(t, a)
		t.Errorf("%s: no answer while the change was held; it answered after %v, once released (err %v)", a.call.name, r.after, r.err)
	}
	s.passStep.Store(nil)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep), "the write-ahead log did not drain")
	for _, a := range answers {
		if !a.waiting && a.err == nil && a.call.left != nil {
			f.kept(a)
		}
	}
}

// Recovery from the admin API is a change to the project it recovers: a delete, a move or a rename
// of that project does not act under it.
func TestBackgroundPasses_ARecoveryKeepsItsProjectInPlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackgroundPasses_ARecoveryKeepsItsProjectInPlace")()
	ctx := context.Background()
	recoveries := []struct {
		name, stage string
		arrange     func(f *passFixture) func() error
	}{
		{"RepairTrackedChanges", "recover.adopt", func(f *passFixture) func() error {
			handEdited(f)
			return func() error { _, err := f.s.RepairTrackedChanges(ctx, "ns", "big"); return err }
		}},
		{"RestoreToLatest", "recover.restore", func(f *passFixture) func() error {
			handEdited(f)
			return func() error { return f.s.RestoreToLatest(ctx, "ns", "big") }
		}},
	}
	changes := []passCall{
		{name: "delete_project", run: func(s *FSGitStorage, _, _ string) error { return s.DeleteProject(ctx, "ns", "big") }},
		{name: "move_project", run: func(s *FSGitStorage, _, _ string) error { return s.MoveProject(ctx, "ns", "big", "other") }},
		{name: "rename_project", run: func(s *FSGitStorage, _, _ string) error { return s.RenameProject(ctx, "ns", "big", "bigger") }},
		{name: "rename_namespace", run: func(s *FSGitStorage, _, _ string) error { return s.RenameNamespace(ctx, "ns", "nt") }},
	}
	for _, r := range recoveries {
		for _, c := range changes {
			t.Run(r.name+" held, "+c.name, func(t *testing.T) {
				f := newPassFixture(t)
				s := f.s
				recover := r.arrange(f)
				reached, release := make(chan struct{}), make(chan struct{})
				once := make(chan struct{}, 1)
				once <- struct{}{}
				hook := func(stage, _, _, _ string) {
					if stage != r.stage {
						return
					}
					select {
					case <-once:
						close(reached)
						<-release
					default:
					}
				}
				s.passStep.Store(&hook)
				done := make(chan error, 1)
				go func() { done <- recover() }()
				reaches(t, reached, "the recovery was never held")

				a := f.ask("ns/big", []passCall{c})[0]
				close(release)
				recovered := finishes(t, done, "the recovery did not finish after its release")
				if a.waiting {
					a.err = answeredAt(t, a).err
				}
				s.passStep.Store(nil)
				if assert.False(t, a.waiting, "%s: no answer while the recovery was held", c.name) {
					assert.ErrorIs(t, a.err, errWriteInProgress, "%s under a recovery", c.name)
				}
				assert.NoError(t, recovered, "the recovery")
				assert.True(t, hasGitRepo(f.project("ns/big")), "ns/big is where it was")
				for _, gone := range []string{"other/big", "ns/bigger", "nt/big"} {
					_, err := os.Stat(f.project(gone))
					assert.True(t, os.IsNotExist(err), "%s: %v", gone, err)
				}
				assert.Equal(t, StateHealthy, s.State("ns", "big"))
				content, err := os.ReadFile(f.project("ns/big") + "/f00.md")
				assert.NoError(t, err, "the recovered file")
				assert.NotEmpty(t, content)
			})
		}
	}
}
