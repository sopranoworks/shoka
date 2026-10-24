package llm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The overflow signal (2026-08-01). Nothing about a truncated response reached
// Shoka before this: every fromXxx converter read only the content, so
// Usage/FinishReason/StopReason/UsageMetadata were dropped, and the one debug
// fallback (RawResponse) is a 500-char snapshot with usage last in the wire format
// — so it lost the data precisely when there was an answer to explain.
//
// # Why the conclusion crosses this seam and the evidence does not
//
// The evidence is provider-specific in NAME, NESTING, TYPE and VALUE. The prompt
// count is Usage.PromptTokens (openai), Usage.InputTokens (anthropic),
// UsageMetadata.PromptTokenCount (gemini) and prompt_eval_count (ollama native).
// The stop reason is a plain string "length" (openai), a typed StopReason
// "max_tokens" (anthropic), a typed FinishReason "MAX_TOKENS" (gemini) — three Go
// types, three vocabularies — nested per-choice, top-level and per-candidate
// respectively. ollama's n_ctx has no counterpart on any managed API at all.
//
// The CONCLUSION is identical in every case. So each provider reaches the verdict
// with its own SDK's types, in the file that already imports that SDK, and only
// this stdlib-typed conclusion crosses.

// Tristate is a yes/no that can also be "I cannot tell".
//
// It is NOT a bool, and must not be simplified into one. A bool forces a provider
// that reports nothing to answer false — which is a positive CLAIM that the
// response was complete, and that claim would be wrong exactly when it matters
// most. "I checked and it was not truncated" and "I have no idea" are different
// facts with different consequences: the first permits a conclusion, the second
// forbids one.
//
// No code path may treat Unknown as No.
type Tristate uint8

const (
	// Unknown is the zero value on purpose: a provider that fills nothing in
	// reports "I cannot tell", which is the only safe default.
	Unknown Tristate = iota
	No
	Yes
)

func (t Tristate) String() string {
	switch t {
	case Yes:
		return "yes"
	case No:
		return "no"
	default:
		return "unknown"
	}
}

// Overflow is what a caller consumes: a conclusion about the last response, plus
// whatever numbers the backend actually supplied. Its zero value is "nothing is
// known", so a client that does not fill it in degrades correctly.
//
// # Truncated means "cut short by a token limit", not "the context overflowed"
//
// This is a deliberate narrowing of the term, and the distinction matters. On the
// managed APIs a CONTEXT overflow is an ERROR (see ClassifyOverflow), never a stop
// reason; a "length"/"max_tokens"/"MAX_TOKENS" stop there means the OUTPUT hit its
// limit. On ollama a context overflow is silent and appears exactly as a length
// stop with the prompt count pinned at the window.
//
// So Truncated == Yes says the reply was cut short. Deciding WHICH side overflowed
// needs PromptTokens compared against a known window, which is knowledge this
// package does not have — the layer that holds the budget does. That layer can
// upgrade the finding; this one must not guess it.
//
// # The governing rule
//
// A consumer may NARROW a budget on Truncated == Yes even when no number came
// back. It may never WIDEN on a number it inferred. WindowTokens == 0 means "not
// reported" and must never be read as a window; PromptTokens == 0 likewise.
type Overflow struct {
	// Truncated reports whether the reply was cut short by a token limit.
	Truncated Tristate

	// PromptTokens is the backend's own count of the prompt, or 0 if it reported
	// none. Never estimated.
	PromptTokens int

	// WindowTokens is the effective context window IF the backend stated it — only
	// ollama's exceed_context_size_error carries one today. 0 means not reported,
	// and is never a window.
	WindowTokens int
}

// Known reports whether this carries any information at all.
func (o Overflow) Known() bool {
	return o.Truncated != Unknown || o.PromptTokens > 0 || o.WindowTokens > 0
}

// truncatedFromStop maps a provider's stop-reason string to a verdict. The three
// vocabularies are matched case-insensitively in one place so each provider's
// converter stays a one-liner; the values are NOT normalised into a shared
// vocabulary anywhere else, because nothing outside this file needs to see them.
//
// An empty stop reason is Unknown, not No: the field being absent is exactly the
// case where a claim of completeness would be unfounded.
func truncatedFromStop(stop string) Tristate {
	switch strings.ToLower(strings.TrimSpace(stop)) {
	case "":
		return Unknown
	case "length", "max_tokens":
		return Yes
	default:
		// end_turn, stop, tool_use, tool_calls, STOP, content_filter, … — the model
		// finished for a reason that is not a token limit.
		return No
	}
}

// --- context-length failures on the error path -----------------------------

// ollamaExceedContext matches ollama's typed overflow error. Uniquely among the
// backends it reports the window in NAMED FIELDS rather than in prose, so no
// number has to be scraped out of a sentence:
//
//	{"code":400,"type":"exceed_context_size_error",
//	 "message":"request (72106 tokens) exceeds the available context size (65536 tokens), try increasing it",
//	 "n_prompt_tokens":72106,"n_ctx":65536}
var (
	// The backslashes are not decoration: ollama nests the real error as an
	// ESCAPED JSON STRING inside the outer body, so depending on whether a client
	// hands us the decoded inner message or the raw body, the field arrives as
	// "n_ctx" or as \"n_ctx\". Both are accepted rather than betting on one.
	ollamaNCtx    = regexp.MustCompile(`\\?"n_ctx\\?"\s*:\s*(\d+)`)
	ollamaNPrompt = regexp.MustCompile(`\\?"n_prompt_tokens\\?"\s*:\s*(\d+)`)

	// openAILimit matches the documented OpenAI wording, where the numbers exist
	// only in prose: "This model's maximum context length is 4097 tokens. However,
	// you requested 4927 tokens …".
	openAILimit     = regexp.MustCompile(`maximum context length is (\d+) tokens`)
	openAIRequested = regexp.MustCompile(`you requested (\d+) tokens`)

	// lmStudioNCtx and lmStudioNKeep match LM Studio's refusal, whose numbers are
	// BARE PROSE inside a message string rather than JSON fields — MEASURED
	// 2026-08-05 against LM Studio 0.4.19+2:
	//
	//	{"error":"The number of tokens to keep from the initial prompt is greater
	//	 than the context length (n_keep: 9014>= n_ctx: 4096). Try to load the model
	//	 with a larger context length, or provide a shorter input."}
	//
	// ollamaNCtx cannot fire on this: it requires a QUOTED "n_ctx" key, and this one
	// is unquoted. These deliberately do not accept the quoted form either, so the
	// two shapes stay separately attributable.
	//
	// n_keep is the backend's own count of prompt tokens it would have to keep — a
	// statement about the request, which is what PromptTokens is for. It is not
	// relabelled as anything else.
	lmStudioNCtx  = regexp.MustCompile(`(?:^|[^"\w])n_ctx\s*:\s*(\d+)`)
	lmStudioNKeep = regexp.MustCompile(`(?:^|[^"\w])n_keep\s*:\s*(\d+)`)

	// anthropicLimit matches "prompt is too long: 250000 tokens > 200000 maximum".
	// Anthropic has no dedicated error type or code for this — it arrives as a
	// generic invalid_request_error — so the message is the only signal, and its
	// own documentation advises against string-matching messages. Treated as
	// best-effort by design, never as a reliable path.
	anthropicTooLong = regexp.MustCompile(`prompt is too long:\s*(\d+)\s*tokens\s*>\s*(\d+)\s*maximum`)
)

// overflowMarkers are the provider-independent phrases that identify a
// context-length failure even when no number can be extracted. Recognising the
// CONDITION matters on its own: a consumer may narrow on the fact of an overflow
// without knowing its size, and that is the safe direction.
var overflowMarkers = []string{
	"exceed_context_size_error",
	"context_length_exceeded",
	"maximum context length",
	"exceeds the available context size",
	"prompt is too long",
	"too many tokens",
	// LM Studio, measured 2026-08-05: "The number of tokens to keep from the initial
	// prompt IS GREATER THAN THE CONTEXT LENGTH (n_keep: 9014>= n_ctx: 4096)."
	//
	// This phrase was chosen over the more obvious "n_keep", which is a llama.cpp
	// parameter name that could be renamed or appear in an unrelated diagnostic. The
	// phrase states the overflow CONDITION in words — something exceeded the context
	// length — and cannot describe anything else. It is also narrower than a bare
	// "context length" would be, which would fire on LM Studio's own advice sentence
	// ("Try to load the model with a larger context length") and on any error merely
	// mentioning the setting.
	"is greater than the context length",
	// The gemini style (2026-10-24): INVALID_ARGUMENT, "The input token count (N) exceeds
	// the maximum number of tokens allowed (M)." The CONDITION only - no number is taken
	// from it, which is the rule for a marker with no parser behind it, and halving does
	// not need one. Without it the one style this list did not cover fails its first query
	// at the resting window and is never retried (TestRefusalLearning_PerStyle).
	// UNVERIFIED against a real Gemini service: none exists in this environment; the
	// wording is the documented one.
	"exceeds the maximum number of tokens allowed",
}

// ClassifyOverflow reports whether err is a context-length failure, and extracts
// the window and prompt count when the backend supplied them.
//
// It is deliberately SEPARATE from ClassifyError: a context overflow is not a
// backend-health problem. The backend answered correctly — the request was too
// big. Routing it through the health taxonomy would mark a healthy backend as
// broken, the same mistake the empty-answer branch avoids in internal/tools.
//
// On a message it cannot parse, it returns Truncated: Yes with zero numbers — the
// condition without the size. It never guesses a number, and a caller must never
// widen a budget on a zero.
func ClassifyOverflow(err error) (Overflow, bool) {
	if err == nil {
		return Overflow{}, false
	}
	msg := err.Error()
	low := strings.ToLower(msg)

	matched := false
	for _, m := range overflowMarkers {
		if strings.Contains(low, m) {
			matched = true
			break
		}
	}
	if !matched {
		return Overflow{}, false
	}

	out := Overflow{Truncated: Yes}

	// ollama: structured fields, no prose parsing needed.
	if m := ollamaNCtx.FindStringSubmatch(msg); m != nil {
		if n, cerr := strconv.Atoi(m[1]); cerr == nil {
			out.WindowTokens = n
		}
	}
	if m := ollamaNPrompt.FindStringSubmatch(msg); m != nil {
		if n, cerr := strconv.Atoi(m[1]); cerr == nil {
			out.PromptTokens = n
		}
	}
	// LM Studio: bare prose, no JSON fields. Tried after the quoted ollama form so a
	// structured statement always wins, and each extraction is independent — a
	// variant that carries the wording but not the numbers records the CONDITION
	// with no number, which is the governing rule.
	if out.WindowTokens == 0 {
		if m := lmStudioNCtx.FindStringSubmatch(msg); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil {
				out.WindowTokens = n
			}
		}
	}
	if out.PromptTokens == 0 {
		if m := lmStudioNKeep.FindStringSubmatch(msg); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil {
				out.PromptTokens = n
			}
		}
	}
	// OpenAI: prose only.
	if out.WindowTokens == 0 {
		if m := openAILimit.FindStringSubmatch(msg); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil {
				out.WindowTokens = n
			}
		}
	}
	if out.PromptTokens == 0 {
		if m := openAIRequested.FindStringSubmatch(msg); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil {
				out.PromptTokens = n
			}
		}
	}
	// Anthropic: prose only, "N tokens > M maximum".
	if out.WindowTokens == 0 {
		if m := anthropicTooLong.FindStringSubmatch(msg); m != nil {
			if n, cerr := strconv.Atoi(m[2]); cerr == nil {
				out.WindowTokens = n
			}
			if n, cerr := strconv.Atoi(m[1]); cerr == nil && out.PromptTokens == 0 {
				out.PromptTokens = n
			}
		}
	}
	return out, true
}

// String renders an Overflow for a log line, saying "unreported" rather than "0"
// so a reader is never invited to treat a missing number as a measured zero.
func (o Overflow) String() string {
	n := func(v int) string {
		if v == 0 {
			return "unreported"
		}
		return strconv.Itoa(v)
	}
	return fmt.Sprintf("truncated=%s prompt_tokens=%s window_tokens=%s",
		o.Truncated, n(o.PromptTokens), n(o.WindowTokens))
}
