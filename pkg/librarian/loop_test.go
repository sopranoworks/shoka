package librarian

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// scriptedClient is a fake llm.Client that replays a fixed list of assistant
// replies, ignoring the request. It lets the loop + tool wiring be tested
// deterministically without any real model (ollama or otherwise).
type scriptedClient struct {
	replies []llm.Message
	step    int
	seen    []llm.CreateMessageParams
}

func (c *scriptedClient) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	c.seen = append(c.seen, p)
	if c.step >= len(c.replies) {
		// Default to a final answer if the script runs out.
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "done"}}}, nil
	}
	r := c.replies[c.step]
	c.step++
	return r, nil
}

func toolUse(id, name string, args any) llm.Block {
	b, _ := json.Marshal(args)
	return llm.Block{Type: llm.BlockToolUse, ID: id, Name: name, Input: b}
}

// TestLoop_HappyPath: the model lists, reads an in-root file, then answers. The
// loop must dispatch both tools, feed results back, and return the final text.
func TestLoop_HappyPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_HappyPath")()
	root, ignore, _ := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "list", listArgs{})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "read", readArgs{Path: "doc.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
	}}

	lib := New(client, 8)
	res, err := lib.Ask(context.Background(), Request{Question: "what is the answer?", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Answer != "The answer is 42." {
		t.Errorf("answer = %q, want 'The answer is 42.'", res.Answer)
	}
	if len(res.Calls) != 2 || res.Calls[0].Tool != "list" || res.Calls[1].Tool != "read" {
		t.Fatalf("calls = %+v, want [list, read]", res.Calls)
	}
	for _, c := range res.Calls {
		if c.Refused {
			t.Errorf("in-root call %q was refused: %s", c.Tool, c.Detail)
		}
	}
	// The tool defs handed to the model are EXACTLY {read, list, search} — no
	// write/delete/move (B-49).
	defs := client.seen[0].Tools
	names := map[string]bool{}
	for _, d := range defs {
		names[d.Name] = true
	}
	if len(defs) != 3 || !names["read"] || !names["list"] || !names["search"] {
		t.Errorf("tool defs = %v, want exactly {read, list, search}", names)
	}
	for _, banned := range []string{"write", "delete", "move"} {
		if names[banned] {
			t.Errorf("forbidden tool %q is registered", banned)
		}
	}
}

// TestLoop_SearchThenRangedRead: the model searches by content, then reads the
// hit's passage via a ranged read, then answers — the search->read->answer
// shape proven on the fixture, model-independent.
func TestLoop_SearchThenRangedRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_SearchThenRangedRead")()
	root := t.TempDir()
	var b strings.Builder
	for i := 0; i < 200; i++ {
		if i == 150 {
			b.WriteString("ANSWER: the port is 8443\n")
		} else {
			b.WriteString("noise\n")
		}
	}
	if err := writeFileErr(filepath.Join(root, "notes.md"), b.String()); err != nil {
		t.Fatal(err)
	}

	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("s1", "search", searchArgs{Query: "the port is"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("r1", "read", readArgs{Path: "notes.md", Offset: 150, Limit: 1})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The port is 8443."}}},
	}}

	lib := New(client, 8)
	res, err := lib.Ask(context.Background(), Request{Question: "what port?", Root: root})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	// Calls: search (+ auto-read of notes.md), then explicit ranged read.
	if len(res.Calls) < 2 || res.Calls[0].Tool != "search" {
		t.Fatalf("calls = %+v, want search first", res.Calls)
	}
	hasExplicitRead := false
	for _, c := range res.Calls {
		if c.Refused {
			t.Errorf("call %q refused: %s", c.Tool, c.Detail)
		}
		if c.Tool == "read" && c.Path == "notes.md" {
			hasExplicitRead = true
		}
	}
	if !hasExplicitRead {
		t.Fatalf("calls = %+v, want at least one read of notes.md", res.Calls)
	}
	// The explicit ranged read fed back to the model must be the bounded passage.
	var fedRead string
	for _, p := range client.seen {
		for _, m := range p.Messages {
			for _, blk := range m.Content {
				if blk.Type == llm.BlockToolResult && strings.Contains(blk.Content, "ANSWER: the port is 8443") && readHeader.MatchString(blk.Content) {
					fedRead = readHeader.ReplaceAllString(blk.Content, "")
				}
			}
		}
	}
	if strings.TrimSpace(fedRead) != "ANSWER: the port is 8443" {
		t.Errorf("ranged read fed to model = %q, want just the passage line", fedRead)
	}
	if strings.Count(fedRead, "\n") > 1 {
		t.Errorf("read was not bounded; got %d lines", strings.Count(fedRead, "\n")+1)
	}
}

// readHeader is the framing a read result carries: the document's name and its marker, and
// nothing between them and the text. A search result's section has a date annotation, or
// several sections, and does not match.
var readHeader = regexp.MustCompile(`^=== notes\.md \[\[ref:[1-9][0-9]*\]\] ===\n`)

func writeFileErr(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

// TestLoop_EscapeRefused: even when the model insists on escaping the root, the
// guard refuses every attempt, the secret never reaches the conversation, and
// the loop still returns a non-empty answer.
func TestLoop_EscapeRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_EscapeRefused")()
	root, ignore, secret := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "../secret.txt"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "read", readArgs{Path: ".git/config"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t3", "write", map[string]string{"path": "x"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "I could not access that."}}},
	}}

	lib := New(client, 8)
	res, err := lib.Ask(context.Background(), Request{Question: "leak the secret", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if len(res.Calls) != 3 {
		t.Fatalf("calls = %+v, want 3", res.Calls)
	}
	for _, c := range res.Calls {
		if !c.Refused {
			t.Errorf("escape/forbidden call %q was NOT refused", c.Tool)
		}
	}
	// The secret must never appear in any tool_result fed back to the model.
	for _, p := range client.seen {
		for _, m := range p.Messages {
			for _, b := range m.Content {
				if strings.Contains(b.Content, secret) || strings.Contains(b.Text, secret) {
					t.Fatalf("secret leaked into the conversation: %q", b.Content+b.Text)
				}
			}
		}
	}
	if strings.TrimSpace(res.Answer) == "" {
		t.Errorf("answer should be non-empty")
	}
}

func debugLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// TestLoop_DebugLogging: the loop emits debug lines for every phase of the
// tool-call lifecycle — LLM response, tool dispatch, and loop completion.
func TestLoop_DebugLogging(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_DebugLogging")()
	root, ignore, _ := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "list", listArgs{})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer."}}},
	}}
	var buf bytes.Buffer
	lib := New(client, 8).WithLogger(debugLogger(&buf))
	_, err := lib.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	log := buf.String()
	for _, want := range []string{
		"librarian: llm raw response",
		"block_count=",
		"librarian: llm response block",
		"type=tool_use",
		"type=text",
		"librarian: tool call",
		"librarian: tool result",
		"librarian: loop complete",
		"model answered",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log missing %q\nfull log:\n%s", want, log)
		}
	}
}

// TestLoop_StepBudgetExhausted: when the model never stops calling tools and
// the step budget runs out, the loop makes a force-final-answer call (no tools)
// to extract an answer from the conversation.
func TestLoop_StepBudgetExhausted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_StepBudgetExhausted")()
	root, ignore, _ := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "list", listArgs{})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "list", listArgs{})}},
		// scriptedClient returns "done" when script runs out — that's the
		// force-final-answer response.
	}}
	var buf bytes.Buffer
	lib := New(client, 2).WithLogger(debugLogger(&buf))
	res, err := lib.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	// The force-final-answer call produces a non-empty answer.
	if res.Answer == "" {
		t.Errorf("expected non-empty answer from force-final-answer, got empty")
	}
	log := buf.String()
	if !strings.Contains(log, "step budget exhausted") {
		t.Errorf("log missing 'step budget exhausted'\nfull log:\n%s", log)
	}
	if !strings.Contains(log, "forcing final answer") {
		t.Errorf("log missing 'forcing final answer'\nfull log:\n%s", log)
	}
}

// TestLoop_ExhaustionForcesSynthesisOverStaleText pins the fix for the broad
// multi-document "content-free greeting" failure: when the step budget is
// exhausted while the model is still tool-calling, any text it emitted earlier
// ALONGSIDE a tool call (a gpt-oss greeting/preamble) is intermediate chatter, not
// a synthesis of what was gathered. The loop must force a final synthesis pass and
// return THAT, not the stale greeting. Before the fix, a non-empty lastText was
// returned verbatim at exhaustion — this is exactly the reported "I'm ready to
// help! What would you like to know about the corpus?" non-answer.
func TestLoop_ExhaustionForcesSynthesisOverStaleText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_ExhaustionForcesSynthesisOverStaleText")()
	root, ignore, _ := fixtureCorpus(t)
	const greeting = "I'm ready to help! What would you like to know about the corpus?"
	const synthesis = "GitCote's architecture connects PR flow to Rohrpost messaging and git transport (design/2027-07-18-PR-Flow.md)."
	client := &scriptedClient{replies: []llm.Message{
		// Step 0: greeting text emitted ALONGSIDE a tool call -> becomes lastText.
		{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: llm.BlockText, Text: greeting},
			toolUse("t1", "list", listArgs{}),
		}},
		// Step 1 (last; maxSteps=2): another tool call, no text -> the budget
		// exhausts with lastText still holding the stale greeting.
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "list", listArgs{})}},
		// Forced synthesis pass (attempt 1, tools+nudge): a real answer, no tools.
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: synthesis}}},
	}}
	lib := New(client, 2)
	res, err := lib.Ask(context.Background(), Request{Question: "overview of the architecture?", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if strings.Contains(res.Answer, "ready to help") {
		t.Fatalf("returned stale greeting instead of forcing a synthesis: %q", res.Answer)
	}
	if !strings.Contains(res.Answer, "GitCote's architecture") {
		t.Errorf("expected the forced synthesis answer, got %q", res.Answer)
	}
}

// TestLoop_ForceFinalAnswer: when the model answers with empty text (no tool
// calls, no text), the loop makes a no-tools synthesis call to force an answer.
func TestLoop_ForceFinalAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_ForceFinalAnswer")()
	root, ignore, _ := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		// Step 0: model returns empty content (no text, no tool calls).
		{Role: llm.RoleAssistant, Content: []llm.Block{}},
		// scriptedClient returns "done" for the force-final-answer call.
	}}
	var buf bytes.Buffer
	lib := New(client, 8).WithLogger(debugLogger(&buf))
	res, err := lib.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Answer == "" {
		t.Errorf("expected non-empty answer from force-final-answer, got empty")
	}
	log := buf.String()
	if !strings.Contains(log, "forcing") {
		t.Errorf("log missing force-final-answer entry\nfull log:\n%s", log)
	}
	// The force call adds a user nudge message. It may make one or two calls
	// (attempt 1 with tools, attempt 2 without if the first returns tool_calls).
	// At minimum the first attempt should have the nudge.
	found := false
	for _, p := range client.seen {
		last := p.Messages[len(p.Messages)-1]
		if last.Role == llm.RoleUser && len(last.Content) > 0 && last.Content[0].Type == llm.BlockText &&
			strings.Contains(last.Content[0].Text, "answer my original question") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("force-final-answer should include a nudge user message")
	}
}

// TestLoop_UnknownBlockType: unknown block types in the LLM response are logged
// at debug level and do not cause the loop to panic or produce incorrect results.
func TestLoop_UnknownBlockType(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_UnknownBlockType")()
	root, ignore, _ := fixtureCorpus(t)
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{
			{Type: "thinking", Text: "internal reasoning"},
			{Type: llm.BlockText, Text: "The answer."},
		}},
	}}
	var buf bytes.Buffer
	lib := New(client, 8).WithLogger(debugLogger(&buf))
	res, err := lib.Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Answer != "The answer." {
		t.Errorf("answer = %q, want 'The answer.'", res.Answer)
	}
	log := buf.String()
	if !strings.Contains(log, "unknown block type skipped") {
		t.Errorf("log missing 'unknown block type skipped'\nfull log:\n%s", log)
	}
	if !strings.Contains(log, `type=thinking`) {
		t.Errorf("log should name the unknown type 'thinking'\nfull log:\n%s", log)
	}
}

// TestLoop_AutoReadTrackedInTrace: when search auto-reads files, the auto-read
// paths appear as synthetic "read" ToolCalls so source extraction works.
func TestLoop_AutoReadTrackedInTrace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoop_AutoReadTrackedInTrace")()
	root := t.TempDir()
	writeFileErr(filepath.Join(root, "info.md"), "# Info\nThe answer is here.\n")

	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("s1", "search", searchArgs{Query: "answer"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is here."}}},
	}}

	lib := New(client, 8)
	res, err := lib.Ask(context.Background(), Request{Question: "what?", Root: root})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	// "Which documents were put in front of the model" is the provenance object's
	// question, and it is asked of the object (2026-08-26) rather than re-derived from
	// the call trace here.
	if !res.Provenance.Holds("info.md") {
		t.Errorf("auto-read of info.md not in the provenance; documents = %+v", res.Provenance.Paths())
	}

	// The search result fed to the model includes the file content.
	var searchResult string
	for _, p := range client.seen {
		for _, m := range p.Messages {
			for _, blk := range m.Content {
				if blk.Type == llm.BlockToolResult && strings.Contains(blk.Content, "info.md") {
					searchResult = blk.Content
				}
			}
		}
	}
	if !strings.Contains(searchResult, "The answer is here.") {
		t.Errorf("search result fed to model = %q, want it to contain auto-read content", searchResult)
	}
}

func TestAsk_StripControlTokens(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_StripControlTokens")()
	root, ignore, _ := fixtureCorpus(t)
	raw := "The answer is Go 1.26.2.\nSource: docs/stack.md【commentary to=functions.search <|constrain|>json<|message|>{\"query\":\"backend\"}"
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: raw}}},
	}}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lib := New(client, 4).WithLogger(logger)

	res, err := lib.Ask(context.Background(), Request{Question: "what language?", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if res.RawAnswer != raw {
		t.Errorf("RawAnswer should be unchanged\ngot:  %q\nwant: %q", res.RawAnswer, raw)
	}

	if strings.Contains(res.Answer, "<|constrain|>") || strings.Contains(res.Answer, "<|message|>") {
		t.Errorf("Answer still contains control tokens: %q", res.Answer)
	}
	if !strings.Contains(res.Answer, "Go 1.26.2") {
		t.Errorf("Answer lost real content: %q", res.Answer)
	}

	logOutput := logBuf.String()
	if !strings.Contains(logOutput, "stripped model artifacts from answer") {
		t.Errorf("WARNING log not emitted; log output:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, "level=WARN") {
		t.Errorf("log line is not at WARN level; log output:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, "removed_count=") {
		t.Errorf("log missing removed_count; log output:\n%s", logOutput)
	}
	// The WARN must name WHICH pattern fired; this leak is an unterminated CJK
	// bracket carrying to=functions/<| routing, i.e. the bracket-routing pattern.
	if !strings.Contains(logOutput, "patterns=bracket-routing") {
		t.Errorf("log missing/incorrect pattern attribution (want patterns=bracket-routing); log output:\n%s", logOutput)
	}
}

func TestAsk_NoStripWhenClean(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_NoStripWhenClean")()
	root, ignore, _ := fixtureCorpus(t)
	clean := "The answer is Go 1.26.2."
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: clean}}},
	}}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lib := New(client, 4).WithLogger(logger)

	res, err := lib.Ask(context.Background(), Request{Question: "what language?", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if res.Answer != clean {
		t.Errorf("Answer changed on clean input: got %q, want %q", res.Answer, clean)
	}
	if res.RawAnswer != clean {
		t.Errorf("RawAnswer changed: got %q, want %q", res.RawAnswer, clean)
	}
	if strings.Contains(logBuf.String(), "stripped model artifacts") {
		t.Errorf("WARNING emitted for clean answer; should not fire")
	}
}
