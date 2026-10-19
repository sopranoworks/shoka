package librarian

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestAsk_TracePopulated pins P2: Result.Trace carries the loop's structural facts
// (steps, budget exhaustion, forced-final, peak context size, strip patterns) for
// every distinct outcome, driven hermetically by the scripted client — no backend.
func TestAsk_TracePopulated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_TracePopulated")()
	root, ignore, _ := fixtureCorpus(t)
	ask := func(c llm.Client, maxSteps int) Result {
		t.Helper()
		res, err := New(c, maxSteps).Ask(context.Background(),
			Request{Question: "q", Root: root, IgnorePatterns: ignore})
		if err != nil {
			t.Fatalf("Ask: %v", err)
		}
		return res
	}

	t.Run("normal completion", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
		}}
		tr := ask(c, 8).Trace
		if tr.Steps != 1 {
			t.Errorf("Steps = %d, want 1", tr.Steps)
		}
		if tr.BudgetExhausted || tr.ForcedFinal {
			t.Errorf("BudgetExhausted=%v ForcedFinal=%v, want both false", tr.BudgetExhausted, tr.ForcedFinal)
		}
		if tr.MaxContextChars <= 0 {
			t.Errorf("MaxContextChars = %d, want > 0", tr.MaxContextChars)
		}
		if tr.StripPatterns != nil {
			t.Errorf("StripPatterns = %v, want nil (clean answer)", tr.StripPatterns)
		}
	})

	// NoRetrieval (open.md item EM): the fact a caller needs to tell "cited nothing
	// because nothing was read" apart from "cited nothing and that is fine" — both are
	// Citations == nil, so neither Citations nor SearchExhausted (which requires
	// retrieval to have RUN and converged empty) carries this.
	t.Run("no retrieval at all", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
		}}
		tr := ask(c, 8).Trace
		if tr.Searches != 0 {
			t.Fatalf("precondition: Searches = %d, want 0", tr.Searches)
		}
		if !tr.NoRetrieval {
			t.Errorf("NoRetrieval = false, want true: the loop issued no search at all")
		}
	})

	t.Run("a search issued clears NoRetrieval", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("s1", "search", searchArgs{Query: "nothing matches this"})}},
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "I could not find that."}}},
		}}
		tr := ask(c, 8).Trace
		if tr.Searches == 0 {
			t.Fatalf("precondition: Searches = 0, want at least one issued")
		}
		if tr.NoRetrieval {
			t.Errorf("NoRetrieval = true, want false: a search was issued even though it found nothing")
		}
	})

	t.Run("budget exhausted forces synthesis", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "list", listArgs{})}},
			{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "list", listArgs{})}},
			// scriptedClient returns "done" past the end — the forced synthesis answer.
		}}
		tr := ask(c, 2).Trace
		if !tr.BudgetExhausted || !tr.ForcedFinal {
			t.Errorf("BudgetExhausted=%v ForcedFinal=%v, want both true", tr.BudgetExhausted, tr.ForcedFinal)
		}
		if tr.Steps != 2 {
			t.Errorf("Steps = %d, want 2 (== maxSteps)", tr.Steps)
		}
	})

	t.Run("empty mid-loop answer forces final", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{}}, // no text, no tools -> force
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "forced answer"}}},
		}}
		tr := ask(c, 8).Trace
		if !tr.ForcedFinal {
			t.Errorf("ForcedFinal = false, want true")
		}
		if tr.BudgetExhausted {
			t.Errorf("BudgetExhausted = true, want false (forced before budget ran out)")
		}
		if tr.Steps != 1 {
			t.Errorf("Steps = %d, want 1", tr.Steps)
		}
	})

	t.Run("strip patterns recorded", func(t *testing.T) {
		c := &scriptedClient{replies: []llm.Message{
			{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText,
				Text: `The date is July 3, 2026 【commentary to=functions.read <|message|>{"x":1}】`}}},
		}}
		res := ask(c, 8)
		if got := res.Trace.StripPatterns; len(got) != 1 || got[0] != "bracket-routing" {
			t.Errorf("StripPatterns = %v, want [bracket-routing]", got)
		}
		if res.Answer != "The date is July 3, 2026" {
			t.Errorf("Answer = %q, want the stripped text", res.Answer)
		}
	})
}
