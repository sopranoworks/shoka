package llm

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The overflow signal seam (2026-08-01). Hermetic: fixtures shaped like the real
// wire format, decoded through the SDKs' own types, so the field paths are
// exercised rather than asserted.

// --- §6.2 the tristate must not collapse -----------------------------------

// TestTristate_UnknownIsNeverNo is the property the whole design rests on. A bool
// would force a silent provider to CLAIM the response was complete, and that claim
// would be wrong exactly when it matters.
func TestTristate_UnknownIsNeverNo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTristate_UnknownIsNeverNo")()
	if Unknown == No || Unknown == Yes {
		t.Fatal("Unknown must be distinct from both No and Yes")
	}
	// The zero value is Unknown: a provider that fills nothing reports "I cannot
	// tell", which is the only safe default.
	var z Overflow
	if z.Truncated != Unknown {
		t.Errorf("zero Overflow.Truncated = %v, want Unknown", z.Truncated)
	}
	if z.Known() {
		t.Errorf("a zero Overflow must report Known() == false")
	}
	if z.PromptTokens != 0 || z.WindowTokens != 0 {
		t.Errorf("zero Overflow carries numbers: %+v", z)
	}
	// Ordering matters: observeOverflow folds by >, so Yes must outrank No which
	// must outrank Unknown, or a determined verdict could be erased.
	if !(Yes > No && No > Unknown) {
		t.Errorf("ordering broken: Unknown=%d No=%d Yes=%d", Unknown, No, Yes)
	}
}

// TestOverflow_StringNeverPrintsZeroAsAMeasurement guards the rule that a missing
// number must not read as a measured zero.
func TestOverflow_StringNeverPrintsZeroAsAMeasurement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOverflow_StringNeverPrintsZeroAsAMeasurement")()
	s := Overflow{Truncated: Yes}.String()
	if !strings.Contains(s, "prompt_tokens=unreported") || !strings.Contains(s, "window_tokens=unreported") {
		t.Errorf("String() = %q, want unreported for both absent numbers", s)
	}
	s = Overflow{Truncated: No, PromptTokens: 12, WindowTokens: 4096}.String()
	if !strings.Contains(s, "prompt_tokens=12") || !strings.Contains(s, "window_tokens=4096") {
		t.Errorf("String() = %q, want the reported numbers", s)
	}
}

// --- §6.1 per-provider verdicts ---------------------------------------------

// TestTruncatedFromStop covers the three vocabularies in one place: three Go types
// upstream, three spellings, one conclusion.
func TestTruncatedFromStop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTruncatedFromStop")()
	cases := map[string]Tristate{
		"length":     Yes, // openai + ollama
		"max_tokens": Yes, // anthropic
		"MAX_TOKENS": Yes, // gemini — same concept, shouted
		"stop":       No,
		"end_turn":   No, // anthropic
		"STOP":       No, // gemini
		"tool_calls": No,
		"tool_use":   No,
		"":           Unknown, // absent field must NOT read as "complete"
		"   ":        Unknown,
	}
	for in, want := range cases {
		if got := truncatedFromStop(in); got != want {
			t.Errorf("truncatedFromStop(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestOpenAIVerdict decodes a real-shaped ChatCompletion body through the SDK type
// and asserts the converter reads the right field path.
func TestOpenAIVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpenAIVerdict")()
	// Shaped like the measured ollama response (§1.1 of the behaviour report),
	// which is also the hosted OpenAI shape.
	const truncated = `{"id":"chatcmpl-358","object":"chat.completion","model":"m",
	 "choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"length"}],
	 "usage":{"prompt_tokens":65535,"completion_tokens":1,"total_tokens":65536}}`
	const normal = `{"id":"c","object":"chat.completion","model":"m",
	 "choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
	 "usage":{"prompt_tokens":12,"completion_tokens":2,"total_tokens":14}}`
	const noFields = `{"id":"c","object":"chat.completion","model":"m",
	 "choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`

	got := decodeOpenAI(t, truncated)
	if got.Truncated != Yes {
		t.Errorf("truncated: Truncated = %v, want Yes", got.Truncated)
	}
	if got.PromptTokens != 65535 {
		t.Errorf("truncated: PromptTokens = %d, want 65535", got.PromptTokens)
	}
	if got.WindowTokens != 0 {
		t.Errorf("truncated: WindowTokens = %d, want 0 — this provider reports none", got.WindowTokens)
	}

	if got := decodeOpenAI(t, normal); got.Truncated != No || got.PromptTokens != 12 {
		t.Errorf("normal: %+v, want No / 12", got)
	}
	if got := decodeOpenAI(t, noFields); got.Truncated != Unknown {
		t.Errorf("missing finish_reason: Truncated = %v, want Unknown (never No)", got.Truncated)
	}
}

// --- §6.3 the max_tokens false positive --------------------------------------

// TestLengthStopAloneDoesNotProveContextOverflow is the caution from the design's
// §3.3, asserted. A `length` stop also fires on a normal output limit, so this
// layer must report only "cut short" and leave WHICH side overflowed to the layer
// that knows the window.
func TestLengthStopAloneDoesNotProveContextOverflow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLengthStopAloneDoesNotProveContextOverflow")()
	// A tiny prompt that hit an output cap: length stop, prompt count nowhere near
	// any window.
	const outputCapped = `{"id":"c","object":"chat.completion","model":"m",
	 "choices":[{"index":0,"message":{"role":"assistant","content":"a long answer…"},"finish_reason":"length"}],
	 "usage":{"prompt_tokens":37,"completion_tokens":4096,"total_tokens":4133}}`

	got := decodeOpenAI(t, outputCapped)
	if got.Truncated != Yes {
		t.Errorf("Truncated = %v, want Yes — the reply WAS cut short", got.Truncated)
	}
	// The point: no window was invented from this.
	if got.WindowTokens != 0 {
		t.Fatalf("WindowTokens = %d, want 0 — a length stop must never imply a window; "+
			"deciding this was a CONTEXT overflow needs the prompt count compared "+
			"against a known window, which this layer does not have", got.WindowTokens)
	}
	if got.PromptTokens != 37 {
		t.Errorf("PromptTokens = %d, want the backend's own 37", got.PromptTokens)
	}
}

// --- §6.6 ClassifyOverflow ---------------------------------------------------

func TestClassifyOverflow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow")()
	t.Run("ollama: structured fields, no prose parsing", func(t *testing.T) {
		// The measured body, verbatim (behaviour report §1.3).
		err := errors.New(`{"error":"{\"error\":{\"code\":400,` +
			`\"message\":\"request (72106 tokens) exceeds the available context size (65536 tokens), try increasing it\",` +
			`\"type\":\"exceed_context_size_error\",\"n_prompt_tokens\":72106,\"n_ctx\":65536}}"}`)
		got, ok := ClassifyOverflow(err)
		if !ok {
			t.Fatal("not recognised as a context-length failure")
		}
		if got.Truncated != Yes || got.WindowTokens != 65536 || got.PromptTokens != 72106 {
			t.Errorf("got %+v, want Yes / window 65536 / prompt 72106", got)
		}
	})

	t.Run("openai: numbers in prose only", func(t *testing.T) {
		err := errors.New("This model's maximum context length is 4097 tokens. However, " +
			"you requested 4927 tokens (3927 in the messages, 1000 in the completion).")
		got, ok := ClassifyOverflow(err)
		if !ok {
			t.Fatal("not recognised")
		}
		if got.WindowTokens != 4097 || got.PromptTokens != 4927 {
			t.Errorf("got %+v, want window 4097 / requested 4927", got)
		}
	})

	t.Run("anthropic: N tokens > M maximum", func(t *testing.T) {
		err := errors.New("prompt is too long: 250000 tokens > 200000 maximum")
		got, ok := ClassifyOverflow(err)
		if !ok {
			t.Fatal("not recognised")
		}
		if got.WindowTokens != 200000 || got.PromptTokens != 250000 {
			t.Errorf("got %+v, want window 200000 / prompt 250000", got)
		}
	})

	t.Run("unparseable degrades to the CONDITION without a number", func(t *testing.T) {
		// Recognisable as an overflow, but no extractable figures — a future
		// rewording, or a localised message.
		err := errors.New("context_length_exceeded: the request was too large")
		got, ok := ClassifyOverflow(err)
		if !ok {
			t.Fatal("the condition must still be recognised when the numbers are not")
		}
		if got.Truncated != Yes {
			t.Errorf("Truncated = %v, want Yes — the fact of the overflow is usable alone", got.Truncated)
		}
		if got.WindowTokens != 0 || got.PromptTokens != 0 {
			t.Fatalf("got %+v, want zeroes — a failed parse must NEVER produce a number", got)
		}
	})

	t.Run("an unrelated failure is not an overflow", func(t *testing.T) {
		for _, msg := range []string{"connection refused", "invalid api key", "model not found"} {
			if _, ok := ClassifyOverflow(errors.New(msg)); ok {
				t.Errorf("%q was misread as a context-length failure", msg)
			}
		}
		if _, ok := ClassifyOverflow(nil); ok {
			t.Error("nil was misread as a failure")
		}
	})
}

// TestClassifyOverflowIsNotAHealthFailure pins the separation: an overflow is not a
// broken backend. The backend answered correctly; the request was too big.
func TestClassifyOverflowIsNotAHealthFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflowIsNotAHealthFailure")()
	err := errors.New("prompt is too long: 250000 tokens > 200000 maximum")
	if _, ok := ClassifyOverflow(err); !ok {
		t.Fatal("precondition")
	}
	// ClassifyError treats any non-nil error as a fault — which is exactly why
	// overflow is classified separately and must not be routed through it.
	if got := ClassifyError(err); got.Kind == HealthReady {
		t.Errorf("precondition: ClassifyError = %v; the two must stay separate", got.Kind)
	}
}

// --- §6.5 rawSnapshot ---------------------------------------------------------

// TestRawSnapshotRetainsUsage is the fix: usage is serialised LAST, so a head-only
// snapshot lost it precisely when the response was long enough to be worth
// diagnosing.
func TestRawSnapshotRetainsUsage(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRawSnapshotRetainsUsage")()
	type usage struct {
		PromptTokens int `json:"prompt_tokens"`
	}
	type resp struct {
		Content string `json:"content"`
		Usage   usage  `json:"usage"`
	}
	// Comfortably past the cap, so the old head-only form would have kept none of
	// the tail.
	big := resp{Content: strings.Repeat("an answer with real content. ", 100), Usage: usage{PromptTokens: 65535}}

	snap := rawSnapshot(big)
	if len(snap) > rawResponseMaxLen+64 {
		t.Errorf("snapshot is %d chars — it must stay a bounded log line", len(snap))
	}
	if !strings.Contains(snap, "prompt_tokens") {
		t.Fatalf("the snapshot lost the usage block, which is the whole point of the fix:\n%s", snap)
	}
	if !strings.Contains(snap, "65535") {
		t.Errorf("the snapshot kept the key but lost the value:\n%s", snap)
	}
	if !strings.Contains(snap, "elided") {
		t.Errorf("an elided snapshot must say so, or a reader takes it for the whole response")
	}
	// A short response is untouched.
	small := rawSnapshot(resp{Content: "hi", Usage: usage{PromptTokens: 3}})
	if strings.Contains(small, "elided") {
		t.Errorf("a short response must not be marked elided: %s", small)
	}
}

// --- helpers -----------------------------------------------------------------

// decodeOpenAI runs a wire-format body through the SDK's OWN type and the REAL
// converter, so the field path (Choices[0].FinishReason, Usage.PromptTokens) is
// exercised rather than asserted against a hand-built struct.
func decodeOpenAI(t *testing.T, body string) Overflow {
	t.Helper()
	var resp openai.ChatCompletion
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("fixture does not decode into the SDK type: %v", err)
	}
	return fromOpenAIMessage(&resp).Overflow
}
