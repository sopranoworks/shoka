package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readThenAnswer reads doc.md and then answers; it records how many times it was called.
type readThenAnswer struct{ calls int }

func (c *readThenAnswer) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if c.calls == 1 {
		in, _ := json.Marshal(map[string]any{"path": "doc.md"})
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockToolUse, ID: "t1", Name: "read", Input: in}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}}, nil
}

func askWith(t *testing.T, returnPassages bool) AskTheLibrarianOutput {
	t.Helper()
	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("default", "p"))
	_, err = s.WriteFileVersioned("default", "p", "doc.md", "# Doc\n\nthe answer is 42\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	h := AskTheLibrarianHandlerReturning(s, librarian.New(&readThenAnswer{}, 4), nil, returnPassages)
	res, out, err := h(context.Background(), nil, AskTheLibrarianInput{Namespace: "default", ProjectName: "p", Question: "What is the answer?"})
	require.NoError(t, err)
	require.Nil(t, res, "a success returns no explicit result")
	return out
}

// With the switch on the result carries what was read and no answer; with it off the tool answers
// and carries no passages.
func TestAskTheLibrarian_ReturnPassagesCarriesWhatWasReadAndNoAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_ReturnPassagesCarriesWhatWasReadAndNoAnswer")()
	on := askWith(t, true)
	assert.Empty(t, on.Answer)
	assert.Empty(t, on.References)
	require.Len(t, on.Passages, 1)
	assert.Equal(t, "doc.md", on.Passages[0].Path)
	assert.Equal(t, "[[ref:1]]", on.Passages[0].Marker)
	assert.Contains(t, on.Passages[0].Text, "the answer is 42")

	off := askWith(t, false)
	assert.Equal(t, "The answer is 42.", off.Answer)
	assert.Empty(t, off.Passages)
}
