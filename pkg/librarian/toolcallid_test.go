package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Deterministic tool-call IDs (2026-08-06).
//
// ollama mints a random call_<8> per tool call and Shoka echoed it back twice per later
// request, so two runs of the same question were never byte-identical from request 2 onward.
// These pin the substitution and, more importantly, the property that makes it safe: the
// call-to-result binding must survive, including when one reply carries several calls.

func TestToolCallID_IsDerivedFromPosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_IsDerivedFromPosition")()
	reply := llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "thinking"},
		{Type: llm.BlockToolUse, ID: "call_zzzzzzzz", Name: "search"},
		{Type: llm.BlockToolUse, ID: "call_qqqqqqqq", Name: "read"},
	}}
	normalizeToolCallIDs(&reply, 3)

	assert.Equal(t, "call_3_0", reply.Content[1].ID)
	assert.Equal(t, "call_3_1", reply.Content[2].ID,
		"a second call in the SAME reply must get its own id, never a shared one")
	assert.Equal(t, "thinking", reply.Content[0].Text, "non-tool blocks are untouched")
}

// TestToolCallID_IsStableAcrossBackendIDs is the whole point: whatever the backend mints,
// the same conversation produces the same ids.
func TestToolCallID_IsStableAcrossBackendIDs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_IsStableAcrossBackendIDs")()
	mk := func(a, b string) llm.Message {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: a, Name: "search"},
			{Type: llm.BlockToolUse, ID: b, Name: "read"},
		}}
	}
	r1, r2 := mk("call_msjij4vn", "call_jziuq2hg"), mk("call_l91a5sxh", "call_99m8aqwu")
	normalizeToolCallIDs(&r1, 0)
	normalizeToolCallIDs(&r2, 0)
	assert.Equal(t, r1, r2, "two replies differing only in backend-minted ids must normalise equal")
}

// TestToolCallID_UniqueAcrossSteps guards the collision a per-reply counter alone would
// cause: step 0's first call and step 1's first call must not share an id, because both end
// up in the same transcript.
func TestToolCallID_UniqueAcrossSteps(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_UniqueAcrossSteps")()
	seen := map[string]bool{}
	for step := 0; step < 5; step++ {
		reply := llm.Message{Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: "x"}, {Type: llm.BlockToolUse, ID: "y"},
		}}
		normalizeToolCallIDs(&reply, step)
		for _, b := range reply.Content {
			require.False(t, seen[b.ID], "id %q reused across steps", b.ID)
			seen[b.ID] = true
		}
	}
	assert.Len(t, seen, 10)
}

// TestToolCallID_CharacterSetIsPortable: the value goes back to every provider, so keep it
// to what any server will accept as an identifier.
func TestToolCallID_CharacterSetIsPortable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_CharacterSetIsPortable")()
	id := deterministicToolCallID(12, 3)
	assert.Equal(t, "call_12_3", id)
	for _, r := range id {
		ok := r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z')
		assert.True(t, ok, "character %q is not in the portable set", r)
	}
	assert.LessOrEqual(t, len(id), 40, "stay well inside any plausible length bound")
}

// --- the binding, end to end through the loop ---

// twoCallClient answers with TWO tool calls in one reply — the case where a naive scheme
// collides — then, once it has seen both results correctly bound, answers.
type twoCallClient struct {
	calls   int
	seenIDs []string
	bound   map[string]string // tool_use_id -> the content returned for it
	replyID func(int) string  // what the "backend" mints; varied to prove it does not matter
}

func (c *twoCallClient) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if c.calls == 1 {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockToolUse, ID: c.replyID(0), Name: "read",
				Input: json.RawMessage(`{"path":"a.md"}`)},
			{Type: llm.BlockToolUse, ID: c.replyID(1), Name: "read",
				Input: json.RawMessage(`{"path":"b.md"}`)},
		}}, nil
	}
	// Record how the results came back: which id carried which document.
	c.bound = map[string]string{}
	for _, m := range p.Messages {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolUse:
				c.seenIDs = append(c.seenIDs, b.ID)
			case llm.BlockToolResult:
				c.bound[b.ToolUseID] = b.Content
			}
		}
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: "done"},
	}}, nil
}

func bindingCorpusRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("ALPHA content\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "b.md"), []byte("BRAVO content\n"), 0o644))
	return root
}

// TestToolCallID_BindingSurvivesMultiCall drives the real loop: two calls in one reply must
// come back as two DISTINCT results, each bound to the right document.
func TestToolCallID_BindingSurvivesMultiCall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_BindingSurvivesMultiCall")()
	root := bindingCorpusRoot(t)
	for _, tc := range []struct {
		name    string
		replyID func(int) string
	}{
		{"ollama-style random ids", func(i int) string { return []string{"call_msjij4vn", "call_jziuq2hg"}[i] }},
		{"different random ids", func(i int) string { return []string{"call_l91a5sxh", "call_99m8aqwu"}[i] }},
		{"anthropic-style ids", func(i int) string { return []string{"toolu_01PjgRJLbXrX", "toolu_01A09q90qw90"}[i] }},
		{"empty ids (gemini may omit them)", func(int) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &twoCallClient{replyID: tc.replyID}
			l := New(c, 4).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
			res, err := l.Ask(context.Background(), Request{
				Question: "q", Root: root, Corpus: NewFSCorpus(root)})
			require.NoError(t, err)
			assert.Equal(t, "done", res.Answer)

			require.Equal(t, []string{"call_0_0", "call_0_1"}, c.seenIDs,
				"the transcript must carry the deterministic ids, not the backend's")
			require.Len(t, c.bound, 2, "two calls must yield two distinct results, never one merged")
			assert.Contains(t, c.bound["call_0_0"], "ALPHA")
			assert.Contains(t, c.bound["call_0_1"], "BRAVO")
		})
	}
}

// TestToolCallID_NoBackendIDReachesTheWire is the regression this whole change exists to
// prevent: after normalisation, nothing the backend minted survives into the transcript.
func TestToolCallID_NoBackendIDReachesTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCallID_NoBackendIDReachesTheWire")()
	root := bindingCorpusRoot(t)
	c := &twoCallClient{replyID: func(i int) string {
		return fmt.Sprintf("call_backend%d", i)
	}}
	l := New(c, 4).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, err := l.Ask(context.Background(), Request{
		Question: "q", Root: root, Corpus: NewFSCorpus(root)})
	require.NoError(t, err)

	for _, id := range c.seenIDs {
		assert.NotContains(t, id, "backend", "a backend-minted id reached the transcript: %q", id)
	}
	for id := range c.bound {
		assert.NotContains(t, id, "backend", "a backend-minted id reached a tool result: %q", id)
	}
}
