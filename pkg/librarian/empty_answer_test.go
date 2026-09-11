package librarian

import (
	"context"
	"errors"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The silent-empty-answer failure (2026-07-31). ask_the_librarian was observed
// returning {"answer":"","sources":[…]} — retrieval had worked, synthesis produced
// nothing — with NO error and NO WARN, so nothing in the logs marked it as a
// failure at all.
//
// These tests pin the contract that an empty synthesis is a FAILURE, not a
// successful empty answer, for both loop paths that can produce one. They are
// hermetic: the client is scripted, so they run with no backend.

// emptyAfter is an llm.Client that plays `prelude` and then returns replies the
// loop reads as "answered, with nothing to say" — no tool calls and no usable
// text. That is what a backend does when synthesis yields nothing, and unlike
// scriptedClient (which helpfully answers "done" past the end of its script) it
// keeps doing so, including through both forceFinalAnswer attempts.
type emptyAfter struct {
	prelude []llm.Message
	calls   int
}

func (c *emptyAfter) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if len(c.prelude) > 0 {
		m := c.prelude[0]
		c.prelude = c.prelude[1:]
		return m, nil
	}
	// Whitespace-only text: a content block exists, but the loop's TrimSpace check
	// discards it — the realistic shape, and stricter than sending no block at all.
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "  \n "}}}, nil
}

// TestAsk_EmptySynthesisIsAnError_MidLoop is the first path: the model answers
// mid-loop with no tool calls and no text, forceFinalAnswer is invoked, and both
// of its attempts also come back empty. runLoop then returns ("", nil).
func TestAsk_EmptySynthesisIsAnError_MidLoop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_EmptySynthesisIsAnError_MidLoop")()
	root, ignore, _ := fixtureCorpus(t)
	c := &emptyAfter{}

	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})

	if res.Answer != "" {
		t.Fatalf("precondition: Answer = %q, want empty — this test is about the empty case", res.Answer)
	}
	if err == nil {
		t.Fatalf("Ask returned an EMPTY answer with err == nil — the caller has no way to tell " +
			"synthesis failed, which is the reported defect")
	}
	if !errors.Is(err, ErrEmptySynthesis) {
		t.Errorf("err = %v, want it to wrap ErrEmptySynthesis", err)
	}
	// The trace must survive the error so the failure is diagnosable.
	if !res.Trace.ForcedFinal {
		t.Errorf("Trace.ForcedFinal = false, want true (forceFinalAnswer ran)")
	}
	if res.Trace.Steps == 0 {
		t.Errorf("Trace.Steps = 0, want the step count to be recorded")
	}
}

// TestAsk_EmptySynthesisIsAnError_BudgetExhausted is the second path: the model
// only ever issues tool calls, the step budget runs out, the forced synthesis is
// empty, and the fallback to intermediate text finds nothing either.
func TestAsk_EmptySynthesisIsAnError_BudgetExhausted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_EmptySynthesisIsAnError_BudgetExhausted")()
	root, ignore, _ := fixtureCorpus(t)
	c := &emptyAfter{prelude: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "list", listArgs{})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "list", listArgs{})}},
	}}

	res, err := New(c, 2).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})

	if res.Answer != "" {
		t.Fatalf("precondition: Answer = %q, want empty", res.Answer)
	}
	if err == nil {
		t.Fatalf("Ask returned an EMPTY answer with err == nil after budget exhaustion")
	}
	if !errors.Is(err, ErrEmptySynthesis) {
		t.Errorf("err = %v, want it to wrap ErrEmptySynthesis", err)
	}
	if !res.Trace.BudgetExhausted {
		t.Errorf("Trace.BudgetExhausted = false, want true")
	}
	// The tool calls that DID happen must survive, so the caller can still report
	// which sources were read — the observed symptom had correct sources.
	if len(res.Calls) == 0 {
		t.Errorf("Calls is empty, want the tool calls that were made to survive the error")
	}
}

// TestAsk_NonEmptyAnswerStillSucceeds is the regression guard: making the empty
// case loud must not make the ordinary case noisy.
func TestAsk_NonEmptyAnswerStillSucceeds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_NonEmptyAnswerStillSucceeds")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
	}}

	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask on a normal answer: unexpected error %v", err)
	}
	if res.Answer != "The answer is 42." {
		t.Errorf("Answer = %q, want the model's text unchanged", res.Answer)
	}
}

// TestAsk_StrippedToNothingIsAlsoAnError covers the adjacent case: the model DID
// produce text, but every byte of it was removed as a model artifact. The caller
// sees the same empty string, so it must get the same signal — and RawAnswer must
// keep the removed bytes so the cause is recoverable.
func TestAsk_StrippedToNothingIsAlsoAnError(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_StrippedToNothingIsAlsoAnError")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "<|channel|>analysis<|message|>"}}},
	}}

	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})
	// If the fixture no longer strips to nothing, the harmony-only answer this case
	// exists for now reaches the caller as text — and NEITHER half of this test ran:
	// not the strip, and not the empty-synthesis handling below it. That is the
	// regression, not a reason to stand down. It was a t.Skipf from 2026-08-03 to
	// 2026-08-21. The pattern that must reduce it is harmonyArtifactRes[0]
	// ("angle-channel", loop.go:983); the handling it gates is librarian.go:881.
	if res.Answer != "" {
		t.Fatalf("the strip no longer reduces the harmony-only fixture to nothing: Answer = %q.\n"+
			"harmonyArtifactRes[0] (angle-channel, loop.go:983) is what must remove it; until it does, "+
			"a commentary-channel leak reaches the caller as the answer, and this test checked neither "+
			"the strip nor the ErrEmptySynthesis handling at librarian.go:881", res.Answer)
	}
	if err == nil {
		t.Fatalf("an answer stripped to nothing returned err == nil")
	}
	if !errors.Is(err, ErrEmptySynthesis) {
		t.Errorf("err = %v, want it to wrap ErrEmptySynthesis", err)
	}
	if res.RawAnswer == "" {
		t.Errorf("RawAnswer is empty, want the pre-strip text preserved for diagnosis")
	}
}
