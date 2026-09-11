package librarian

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The overflow verdict's path into Result.Trace (2026-08-01). Nothing acts on it
// yet — the window-derivation policy that consumes it is a separate change — so
// these pin that it ARRIVES and that its absence degrades correctly.

// TestTrace_ClientWithoutOverflowYieldsUnknown is §6.4: the scripted client fills
// no Overflow at all, which is exactly a provider that reports nothing. It must
// surface as Unknown with no numbers, and nothing may break.
func TestTrace_ClientWithoutOverflowYieldsUnknown(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTrace_ClientWithoutOverflowYieldsUnknown")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
	}}
	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Trace.Overflow.Truncated != llm.Unknown {
		t.Errorf("Truncated = %v, want Unknown — a silent provider must never claim completeness",
			res.Trace.Overflow.Truncated)
	}
	if res.Trace.Overflow.WindowTokens != 0 || res.Trace.Overflow.PromptTokens != 0 {
		t.Errorf("numbers invented from a silent provider: %+v", res.Trace.Overflow)
	}
	if res.Answer != "The answer is 42." {
		t.Errorf("the ordinary path changed: %q", res.Answer)
	}
}

// TestTrace_VerdictReachesTheTrace pins that a reported verdict survives the loop.
func TestTrace_VerdictReachesTheTrace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTrace_VerdictReachesTheTrace")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{{
		Role:     llm.RoleAssistant,
		Content:  []llm.Block{{Type: llm.BlockText, Text: "partial…"}},
		Overflow: llm.Overflow{Truncated: llm.Yes, PromptTokens: 65535},
	}}}
	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Trace.Overflow.Truncated != llm.Yes {
		t.Errorf("Truncated = %v, want Yes", res.Trace.Overflow.Truncated)
	}
	if res.Trace.Overflow.PromptTokens != 65535 {
		t.Errorf("PromptTokens = %d, want 65535", res.Trace.Overflow.PromptTokens)
	}
}

// TestObserveOverflow_YesIsStickyAndUnknownNeverErases is the fold rule: one
// truncated round-trip in a loop of twelve is the fact worth surfacing, and a
// later "I cannot tell" must not erase it.
func TestObserveOverflow_YesIsStickyAndUnknownNeverErases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestObserveOverflow_YesIsStickyAndUnknownNeverErases")()
	var tr loopTrace
	tr.observeOverflow(llm.Overflow{Truncated: llm.Yes, PromptTokens: 65535, WindowTokens: 65536})
	tr.observeOverflow(llm.Overflow{Truncated: llm.Unknown})
	if tr.Overflow.Truncated != llm.Yes {
		t.Errorf("Unknown erased a Yes: %v", tr.Overflow.Truncated)
	}
	tr.observeOverflow(llm.Overflow{Truncated: llm.No})
	if tr.Overflow.Truncated != llm.Yes {
		t.Errorf("a later clean reply erased the Yes: %v", tr.Overflow.Truncated)
	}
	if tr.Overflow.WindowTokens != 65536 {
		t.Errorf("a reported window was lost: %+v", tr.Overflow)
	}

	// And the other direction: No must survive a later Unknown.
	var tr2 loopTrace
	tr2.observeOverflow(llm.Overflow{Truncated: llm.No})
	tr2.observeOverflow(llm.Overflow{Truncated: llm.Unknown})
	if tr2.Overflow.Truncated != llm.No {
		t.Errorf("Unknown erased a No: %v", tr2.Overflow.Truncated)
	}
}
