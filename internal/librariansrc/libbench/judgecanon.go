package libbench

// The judge's evaluation state, and the displacement that makes runs comparable (2026-08-10).
//
// Measured with full request/response capture: at temperature 0 a byte-identical request to a
// model served by a llama.cpp-family engine returns DIFFERENT completions depending on the
// KV-prefix cache state its prompt was evaluated under. The judge is served by the same engine
// family and carries the same sensitivity (its batch-shape lag was measured 2026-08-08), so a
// comparison that does not pin the judge's state is not pinned.

import (
	"context"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// canonicalTopics are the four displacing prompts' subjects. Mutually distinct so no prompt is
// served from another's cached prefix; fixed so the canonical state is the SAME state in every
// run.
var canonicalTopics = []string{
	"harbour ledger", "alpine railway timetable", "glass kiln inventory", "tidal bore survey",
}

// CanonicalizeJudgeState displaces the judge's KV-prefix cache: four distinct (query, passage)
// pairs, fixed text, one passage per request - the shipped request shape.
func CanonicalizeJudgeState(ctx context.Context, ce llm.Ranker) error {
	for _, topic := range canonicalTopics {
		if _, err := ce.Rerank(ctx, "displacing query about the "+topic,
			[]string{"A passage recounting the " + topic + " at bureaucratic length."}); err != nil {
			return fmt.Errorf("displacing judge pair %q: %w", topic, err)
		}
	}
	return nil
}
