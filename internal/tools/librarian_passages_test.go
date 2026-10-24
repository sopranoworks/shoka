package tools

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answersAtOnce answers without reading, and counts its calls: with the switch on it must
// never be called at all.
type answersAtOnce struct{ calls int }

func (c *answersAtOnce) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}}, nil
}

func askWith(t *testing.T, returnPassages bool) (AskTheLibrarianOutput, *answersAtOnce) {
	t.Helper()
	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("default", "p"))
	_, err = s.WriteFileVersioned("default", "p", "doc.md", "# Doc\n\nthe answer is 42\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	c := &answersAtOnce{}
	h := AskTheLibrarianHandlerReturning(s, librarian.New(c, 4), nil, returnPassages)
	res, out, err := h(context.Background(), nil, AskTheLibrarianInput{Namespace: "default", ProjectName: "p", Question: "answer"})
	require.NoError(t, err)
	require.Nil(t, res, "a success returns no explicit result")
	return out, c
}

// With the switch on the result carries what the search returned and no answer, and the chat
// model is never consulted; with it off the tool answers and carries no passages.
func TestAskTheLibrarian_ReturnPassagesCarriesTheSearchRowsAndNoModelIsConsulted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_ReturnPassagesCarriesTheSearchRowsAndNoModelIsConsulted")()
	on, c := askWith(t, true)
	assert.Zero(t, c.calls, "no chat model is consulted")
	assert.Empty(t, on.Answer)
	assert.Empty(t, on.References)
	require.Len(t, on.Passages, 1)
	assert.Equal(t, "doc.md", on.Passages[0].Path)
	assert.Equal(t, "[[ref:1]]", on.Passages[0].Marker)
	assert.Equal(t, librarian.ReferenceRead, on.Passages[0].Status)
	assert.Contains(t, on.Passages[0].Text, "the answer is 42")

	off, c2 := askWith(t, false)
	assert.Equal(t, 1, c2.calls)
	assert.Equal(t, "The answer is 42.", off.Answer)
	assert.Empty(t, off.Passages)
}
