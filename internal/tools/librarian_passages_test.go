package tools

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func askPassages(t *testing.T, question string) AskTheLibrarianOutput {
	t.Helper()
	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("default", "p"))
	_, err = s.WriteFileVersioned("default", "p", "doc.md", "# Doc\n\nthe answer is 42\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	h := AskTheLibrarianHandler(s)
	res, out, err := h(context.Background(), nil, AskTheLibrarianInput{Namespace: "default", ProjectName: "p", Question: question})
	require.NoError(t, err)
	require.Nil(t, res, "a success returns no explicit result")
	return out
}

// The result carries what the search returned for the question: the rows in rank order, each
// with its marker, path, status and text.
func TestAskTheLibrarian_ReturnsTheSearchRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_ReturnsTheSearchRows")()
	out := askPassages(t, "answer")
	require.Len(t, out.Passages, 1)
	assert.Equal(t, "doc.md", out.Passages[0].Path)
	assert.Equal(t, "[[ref:1]]", out.Passages[0].Marker)
	assert.Equal(t, librarian.ReferenceRead, out.Passages[0].Status)
	assert.Contains(t, out.Passages[0].Text, "the answer is 42")
	assert.False(t, out.SearchedAndNotFound)
}

// A search with no row is reported as such, not as a failure and not as an empty success.
func TestAskTheLibrarian_NoRowIsSearchedAndNotFound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_NoRowIsSearchedAndNotFound")()
	out := askPassages(t, "zzqxwv jabberwock frumious")
	assert.Empty(t, out.Passages)
	assert.True(t, out.SearchedAndNotFound)
}
