// Package backendprobe provides a never-pulling probe of an LLM backend (ollama at
// :11434/v1, LM Studio at :1234/v1, or a hosted vendor) that the librarian config-bench
// needs before running a matrix: what is the backend's effective context window.
//
// It deliberately lives in the root module beside internal/librariansrc (so the
// future libbench can import it) rather than in pkg/librarian: these are dev/bench
// helpers, not part of the reusable librarian module. The probe never triggers a model
// download or load beyond the single generation it issues against an ALREADY-present
// model.
package backendprobe

import (
	"context"
	"fmt"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// # ModelPresent is REMOVED — 2026-10-22
//
// It listed `GET {base_url}/models` and checked the ids. Listing an inference server's
// catalogue is a question the standing rules do not allow, a hosted vendor answers it
// differently (or not at all), and it needed a credential of its own (OPENAI_API_KEY,
// whichever provider the arm named). Whether a model answers is established by one real
// request through the product's own check (llm.CheckHealth); the bench's preflight makes it.

// ContextProbe is the result of ProbeContextWindow.
type ContextProbe struct {
	SentApproxTokens     int  // our char/4 estimate of the prompt we sent
	ReportedPromptTokens int  // the backend's usage.prompt_tokens for that prompt
	Truncated            bool // the backend reported materially fewer tokens than sent
}

// probeChars is the size of the needle prompt. ~64k chars ≈ ~16k tokens — large
// enough to exceed the common 4k/8k serving defaults so truncation is visible; a
// window larger than this simply reports Truncated=false (window ≥ sent).
const probeChars = 64000

// ProbeContextWindow measures a backend's effective context window by sending a
// large needle prompt as one chat round trip and reading back the backend's own
// prompt-token count. If the backend serves a window smaller than the prompt it
// silently truncates, so the reported prompt_tokens reveals the effective window
// (the technique from the synthesis-filler investigation, §1b). It uses the given,
// ALREADY-present model and never pulls. The model must answer (the bench's preflight
// establishes that first, with one request).
//
// The round trip goes through llm.NewClient — the same pooled client the product
// uses — rather than a raw POST of this package's own: since 2026-09-07 no code in the
// tree issues an inference request outside a pool worker, and the count the probe
// reads is the one every provider already carries on its reply (llm.Message.Overflow,
// PromptTokens). Temperature 0 is the client's default.
func ProbeContextWindow(ctx context.Context, provider, baseURL, model string) (ContextProbe, error) {
	needle := strings.Repeat("The quarterly logistics report notes that throughput stayed stable. ", probeChars/67)
	sentApprox := len(needle) / 4

	client, err := llm.NewClient(llm.LLMConfig{Provider: provider, BaseURL: baseURL, Model: model})
	if err != nil {
		return ContextProbe{}, err
	}
	reply, err := client.CreateMessage(ctx, llm.CreateMessageParams{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.Block{{Type: llm.BlockText, Text: needle}}}},
		// The probe reads reply.Overflow.PromptTokens; it never reads the
		// completion. One token is the smallest bound every provider's SDK
		// accepts, so the backend pays one prefill and (at most) one generated
		// token instead of up to defaultMaxTokens (open.md item CI).
		MaxTokens: 1,
	})
	if err != nil {
		return ContextProbe{}, fmt.Errorf("probe context at %s: %w", baseURL, err)
	}
	reported := reply.Overflow.PromptTokens
	return ContextProbe{
		SentApproxTokens:     sentApprox,
		ReportedPromptTokens: reported,
		// A small margin absorbs char/4-vs-tokenizer estimation error; a real
		// truncation (e.g. 16k sent, 4095 reported) is far outside it.
		Truncated: reported > 0 && reported+256 < sentApprox,
	}, nil
}
