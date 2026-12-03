package tools

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/reposcaffold"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// adopting is a whole-namespace namespace_recover adopt, answered as a client reads it: every
// line of it.
func adopting(t *testing.T, s *storage.FSGitStorage, ns string) string {
	in := NamespaceRecoverInput{Action: "adopt", Namespace: ns}
	res, out, err := NamespaceRecoverHandler(s)(superUser, nil, in)
	assert.NoError(t, err)
	assert.Nil(t, res, "a refusal")
	return RenderNamespaceRecover(in, out)
}

// Two adoptions of one namespace run side by side over two unmanaged projects: the first is held
// between the two, the second runs to its end meanwhile. Each answer names what that call
// adopted, so the two name different projects and between them both.
func TestNamespaceAdopt_TwoSideBySideEachNameWhatTheyAdopted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNamespaceAdopt_TwoSideBySideEachNameWhatTheyAdopted")()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	for _, name := range []string{"one", "two"} {
		// Scaffolded beside the store, which is not told of it.
		_, err := reposcaffold.Create(dir, "found", name, reposcaffold.Options{})
		require.NoError(t, err)
	}

	held, release := make(chan struct{}), make(chan struct{})
	var arrived atomic.Int64
	s.SetDecidedHook(func(op, name string) {
		if op == "adopt.next" && name == "found/two" && arrived.Add(1) == 1 {
			close(held)
			<-release
		}
	})
	first := make(chan string, 1)
	go func() { first <- adopting(t, s, "found") }()
	<-held
	second := adopting(t, s, "found")
	close(release)
	answers := []string{<-first, second}

	t.Logf("the two answers: %q", answers)
	var named []string
	for _, answer := range answers {
		for _, line := range strings.Split(strings.TrimSpace(answer), "\n") {
			project, ok := strings.CutPrefix(line, "adopted ")
			if assert.True(t, ok, "an answer that names what it adopted, got %q", answer) {
				named = append(named, project)
			}
		}
	}
	slices.Sort(named)
	assert.Equal(t, []string{"found/one", "found/two"}, named, "the two answers: %q", answers)
	assert.Equal(t, "nothing to adopt: namespace found and its projects are already managed", adopting(t, s, "found"))
}
