package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// What an embedding endpoint says when the input is longer than it will take, and how a
// caller reads it.
//
// # Why this exists
//
// The request width Shoka embeds with (until 2026-09-06 the chunk-size bound) is DERIVED, and until now it was derived from a
// constant: an assumed token limit times an assumed characters-per-token ratio. Both
// assumptions are about the endpoint, and neither was ever asked of it. When they are
// wrong the endpoint refuses every chunk and the project does not index at all — measured
// 2026-09-02 over a real 113-document project, where a bound assuming 2048 tokens met a
// backend serving 512.
//
// The endpoint DOES state its limit. Not in its metadata — `/v1/models` carries model ids
// and nothing else on the backend this was measured against — but in the refusal itself,
// which names its own context and the token count of what it was sent. That is the only
// place the two numbers exist, and this is what reads them.
//
// # It reads STRUCTURE, never prose
//
// Only the named JSON fields. The same backend answers a much larger input with a generic
// `500` whose message carries a count in a sentence and no fields at all, and about a
// DIFFERENT limit (a batch size, not a context) — so a reader that scraped prose would
// derive a chunk bound from a number about something else. Nothing is parsed out of a
// message string here, and an error carrying no fields reports nothing rather than a
// guess.

// InputTooLarge is an endpoint refusing an input for exceeding its own context, with both
// of the numbers it stated: what it counted, and what it will take.
//
// # It is a fact, not a threshold
//
// Neither number is written anywhere in this repository. They arrive with a refusal, from
// the endpoint that issued it, and they are the endpoint's own — a different backend, or
// the same one reconfigured, states different ones and the caller derives from those.
type InputTooLarge struct {
	// PromptTokens is what the endpoint counted for the input it refused.
	PromptTokens int
	// MaxTokens is the endpoint's own context limit, as it stated it.
	MaxTokens int
	// RefusedBytes is the length of the text the endpoint was given, when the caller knows
	// which text that was. It is the ONE thing an endpoint cannot report and a caller
	// always has, and it is the denominator of the ratio a caller derives a bound from.
	//
	// It is zero when the caller cannot attribute the count — a refusal that came back
	// from a request carrying several inputs names a token count without saying which of
	// them it counted, and a length asserted there would be a length nobody measured.
	RefusedBytes int
	// Err is the refusal this was read out of.
	Err error
}

func (e *InputTooLarge) Error() string {
	return fmt.Sprintf("the embedding endpoint refused an input of %d tokens against its own limit of %d: %v",
		e.PromptTokens, e.MaxTokens, e.Err)
}

func (e *InputTooLarge) Unwrap() error { return e.Err }

// inputLimitFields are the two the refusal must carry. They are llama.cpp's spelling, and
// they are named here rather than guessed at because a field a client cannot name is a
// field it cannot rely on: an endpoint that spells them differently reports nothing
// through this reader, which is the honest outcome and not a degraded one.
type inputLimitFields struct {
	NPromptTokens int `json:"n_prompt_tokens"`
	NCtx          int `json:"n_ctx"`
}

// InputLimitFrom reads an endpoint's stated context limit out of an error, or reports nil.
//
// nil is the ordinary answer and means exactly one thing: THIS error does not state a
// limit. A caller that gets nil has nothing to derive from and must not invent one.
//
// # It is a HINT, and it decides nothing
//
// nil means "no limit was stated", never "do not retry". Both callers narrow on the fact
// that a request came back an error instead of a vector, and halve when nothing was stated
// (llm.probeInputCapacity, storage.narrowedWidth); what this adds, when an endpoint does
// answer structurally, is the right width at the first retry instead of after two or three
// halvings. Until 2026-09-04 storage's per-file narrowing ran ONLY on a non-nil result, so
// a backend that refuses in a shape nobody has met had the document dropped — which is
// what "must not invent a limit" was never meant to license, and what a rule nobody can
// check against the shapes that exist will always do silently.
//
// The two numbers must both be present and positive, and the count must actually exceed
// the limit — a refusal that says an input of 10 tokens exceeded a limit of 512 is not
// describing this condition, and acting on it would narrow a bound for a reason the
// endpoint did not give.
//
// It searches the error's text for a JSON object carrying the fields, because provider
// SDKs render a failed request as a message with the response body appended and do not
// expose the decoded body. That is a property of the transport and it is read the only way
// it can be; what is NOT done is reading anything that is not one of the two named fields.
func InputLimitFrom(err error) *InputTooLarge {
	if err == nil {
		return nil
	}
	var already *InputTooLarge
	if errors.As(err, &already) {
		return already
	}
	text := err.Error()
	for start := strings.IndexByte(text, '{'); start >= 0; start = strings.IndexByte(text, '{') {
		if lim := decodeInputLimit(text[start:]); lim != nil {
			lim.Err = err
			return lim
		}
		text = text[start+1:]
	}
	return nil
}

// decodeInputLimit decodes the LONGEST JSON value the text starts with, and reports the
// two fields if that value carries them at any depth the fields are named at. A provider's
// body nests them under "error"; a bare body does not; both are read by trying the
// document and then its "error" member, and nothing else is searched.
func decodeInputLimit(s string) *InputTooLarge {
	dec := json.NewDecoder(strings.NewReader(s))
	var doc struct {
		inputLimitFields
		Error inputLimitFields `json:"error"`
	}
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	for _, f := range []inputLimitFields{doc.inputLimitFields, doc.Error} {
		if f.NPromptTokens > 0 && f.NCtx > 0 && f.NPromptTokens > f.NCtx {
			return &InputTooLarge{PromptTokens: f.NPromptTokens, MaxTokens: f.NCtx}
		}
	}
	return nil
}
