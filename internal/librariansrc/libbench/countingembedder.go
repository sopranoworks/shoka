package libbench

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// CountingEmbedder counts every request that reaches an embedding endpoint, and can
// refuse some of them. It is deliberately NOT a dispatcher and NOT a batch embedder: one
// call here is one request there, which is what makes "the wait sent nothing" a countable
// claim.
//
// It vectorises with HashEmbedder, so an index built through it is the ordinary
// stand-in's index; what it adds is the count.
//
// # Why it is here rather than in a test file
//
// It was written for indexwait_test.go, one module over from the second site that needs
// it (tests/librarian_standin_mcp_test.go, 2026-09-03, open.md B). A type in a _test.go
// file is importable by nobody, and the alternative was a second copy with a comment
// saying the first could not be imported — the history HashEmbedder's own doc records.
type CountingEmbedder struct {
	HashEmbedder
	// Calls is how many requests have reached this embedder, whatever their outcome.
	Calls atomic.Int64
	// Refuse, when non-empty, is the marker whose texts the endpoint refuses. One
	// document's worth, deliberately: a corpus SHORT ONE VECTOR is the fault this is
	// posing, and it is a different fault from a pass that stopped.
	//
	// Until 2026-09-08 that separation was load-bearing for a second reason as well —
	// three consecutive refusals abandoned the whole pass, so refusing more than one
	// document changed which fault was being posed. That count is gone (open.md CN): a
	// pass now ends early only when the endpoint has STOPPED SERVING, which this
	// embedder never does, so refusing more documents here would now simply leave the
	// index shorter.
	Refuse string
}

func (c *CountingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	c.Calls.Add(1)
	if c.Refuse != "" && strings.Contains(text, c.Refuse) {
		return nil, fmt.Errorf("the endpoint refused this text")
	}
	return c.HashEmbedder.Embed(ctx, text)
}
