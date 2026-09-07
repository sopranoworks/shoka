package libconfig

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// chatWriter is the hypothetical judge's Writer (pkg/search) over Shoka's own chat
// client. It is the whole of the adapter, and it lives here — in the wiring — because
// this is the one place that holds both sides: `search` declares what it needs of a
// writer and never names a chat client; `llm` builds chat clients and never names a
// judge.
//
// What it does NOT do is hold a conversation. One call, one system prompt, one question,
// no tools — the judge needs a completion, and the seam it declared offers nothing more.
// The request goes through the client llm.NewClient built, so it waits on the chat pool
// like every other chat request and is bounded by `librarian.request_timeout`.
type chatWriter struct{ to llm.Client }

// Write asks for the hypothetical answer and returns the text of the reply.
//
// Every text block is concatenated: a provider may split one answer across blocks, and a
// judge that read only the first would silently embed a fragment. A reply with no text at
// all comes back as the empty string, which the judge reads as its own refusal
// (search.ErrNoHypothetical) rather than as an answer.
func (w chatWriter) Write(ctx context.Context, system, question string) (string, error) {
	msg, err := w.to.CreateMessage(ctx, llm.CreateMessageParams{
		System: system,
		Messages: []llm.Message{{
			Role:    llm.RoleUser,
			Content: []llm.Block{{Type: llm.BlockText, Text: question}},
		}},
	})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, blk := range msg.Content {
		if blk.Type == llm.BlockText {
			b.WriteString(blk.Text)
		}
	}
	return b.String(), nil
}
