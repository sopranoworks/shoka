package libbench

// The backend's evaluation state, and the displacement that makes runs comparable
// (2026-08-10).
//
// Measured with full request/response capture: at temperature 0 a byte-identical
// /chat/completions request returns DIFFERENT completions depending on the KV-prefix
// cache state its prompt was evaluated under. Each state serves its variant
// deterministically — 10 of 10 reposts one variant, then, after one interposed request
// and a full re-evaluation (visible as a 3x latency step), 15 of 15 the other — so a
// process is internally deterministic while two processes with different request
// histories can disagree. The quantity is the cached-prefix length the evaluation
// starts from: it sets the batch partition of prompt processing, the partition sets
// the accumulation order, and at a near-tie token the argmax flips. The same mechanism
// was measured on the cross-encoder as its batch-shape sensitivity (2026-08-08).
//
// CanonicalizeBackendState displaces that cache with four long, mutually distinct,
// deterministic prompts, so the next ask is evaluated from a canonical state instead
// of an inherited one. Four, because the server holds more than one cache slot: one
// displacing prompt left the next request still served from an untouched slot
// (measured), while four in sequence forced the cold-evaluation variant 15 of 15
// across three trials.

import (
	"context"
	"fmt"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// canonicalTopics are the four displacing prompts' subjects. Mutually distinct so no
// prompt is served from another's cached prefix; fixed so the canonical state is the
// SAME state in every run.
var canonicalTopics = []string{
	"harbour ledger", "alpine railway timetable", "glass kiln inventory", "tidal bore survey",
}

// CanonicalizeBackendState displaces the chat backend's KV-prefix cache. It costs four
// short generations (roughly ten seconds) and touches nothing but the model's cache —
// no state of the run itself is involved.
func CanonicalizeBackendState(ctx context.Context, client llm.Client) error {
	for _, topic := range canonicalTopics {
		pad := strings.Repeat("Recite considerations about the "+topic+" in painstaking bureaucratic detail. ", 40)
		_, err := client.CreateMessage(ctx, llm.CreateMessageParams{
			System: "You are a terse assistant.",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{
				Type: llm.BlockText,
				Text: pad + "\nReply with the single word OK and nothing else.",
			}}}},
		})
		if err != nil {
			return fmt.Errorf("displacing prompt %q: %w", topic, err)
		}
	}
	return nil
}

// CanonicalizeJudgeState is the cross-encoder's counterpart: the judge is served by the
// same engine family and carries the same evaluation-state sensitivity (its batch-shape
// lag was measured 2026-08-08), so a comparison that pins the chat backend's state and
// not the judge's is only half pinned. Four distinct (query, passage) pairs, fixed text,
// one passage per request — the shipped request shape.
func CanonicalizeJudgeState(ctx context.Context, ce librarian.CrossEncoder) error {
	for _, topic := range canonicalTopics {
		if _, err := ce.Rerank(ctx, "displacing query about the "+topic,
			[]string{"A passage recounting the " + topic + " at bureaucratic length."}); err != nil {
			return fmt.Errorf("displacing judge pair %q: %w", topic, err)
		}
	}
	return nil
}
