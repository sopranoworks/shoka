package librarian

import (
	"context"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Request.Passages: the run hands back what it read and writes no answer.

// The model lists, reads a file and then writes an answer. With Passages the answer is not
// returned, the read comes back with its marker and path, and nothing was generated into it.
func TestAsk_PassagesReturnsWhatWasReadAndNoAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_PassagesReturnsWhatWasReadAndNoAnswer")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "doc.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
	}}

	res, err := New(c, 8).Ask(context.Background(),
		Request{Question: "what is the answer?", Root: root, IgnorePatterns: ignore, Passages: true})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Answer != "" || res.RawAnswer != "" {
		t.Errorf("answer %q / raw %q, want none: the model's reply is not returned", res.Answer, res.RawAnswer)
	}
	if len(res.Passages) != 1 {
		t.Fatalf("passages = %+v, want the one document read", res.Passages)
	}
	p := res.Passages[0]
	if p.Path != "doc.md" || p.Marker != "[[ref:1]]" || !strings.Contains(p.Text, "the answer is 42") {
		t.Errorf("passage = %+v, want doc.md under [[ref:1]] with the document's text", p)
	}
}

// Off, the librarian answers as it did: no passages, the answer.
func TestAsk_PassagesOffIsTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_PassagesOffIsTheAnswer")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "doc.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "The answer is 42."}}},
	}}
	res, err := New(c, 8).Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if res.Answer != "The answer is 42." || res.Passages != nil {
		t.Errorf("answer %q passages %+v, want the answer and no passages", res.Answer, res.Passages)
	}
}

// A run that ends on its step budget composes nothing: it is not an empty synthesis and the
// model is asked for no forced final.
func TestAsk_PassagesAtTheStepBudgetAsksForNoAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAsk_PassagesAtTheStepBudgetAsksForNoAnswer")()
	root, ignore, _ := fixtureCorpus(t)
	c := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "doc.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "read", readArgs{Path: "guide/setup.md"})}},
	}}
	res, err := New(c, 2).Ask(context.Background(),
		Request{Question: "q", Root: root, IgnorePatterns: ignore, Passages: true})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if len(c.seen) != 2 {
		t.Errorf("the model was called %d times, want the 2 steps and no forced final", len(c.seen))
	}
	if res.Answer != "" || len(res.Passages) != 2 || res.Passages[0].Path != "doc.md" || res.Passages[1].Path != "guide/setup.md" {
		t.Errorf("answer %q passages %+v, want both documents in the order read", res.Answer, res.Passages)
	}
	if !res.Trace.BudgetExhausted || res.Trace.ForcedFinal {
		t.Errorf("exhausted %v forced %v, want the budget spent and no forced final", res.Trace.BudgetExhausted, res.Trace.ForcedFinal)
	}
}
