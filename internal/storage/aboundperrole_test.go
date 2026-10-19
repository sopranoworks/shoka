package storage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The operator's rung states TOKENS and spends at most that many BYTES, and an acceptance
// is an acceptance (2026-09-05).
//
// Two claims, and they are the two halves of what that item decided. The operator's own
// number reaches bytes by the CEILING — a token spans at least one byte, so N tokens is
// satisfied by at most N bytes — with no ratio and no margin between what was written and
// what is spent. And a width the endpoint DEMONSTRATED it takes is used as it stands:
// nothing narrows it for safety, because narrowing on a fear costs every deployment
// requests and storage to guard a case none of them has configured.

// TestABoundPerRole_TheOperatorsTokenBoundIsSpentAtTheCeiling is §4's third pin, first half.
//
// It was TestABoundPerRole_TheOperatorsByteBoundIsUsedUnconverted for a few hours on
// 2026-09-05, when the key was spelled `embedding_input_bytes`: it asserted the same
// equality — the number written is the number chunked at — and `bound.Tokens` ZERO, because
// nothing had stated a token count. The key states tokens again now, so the equality is the
// ceiling and `Tokens` carries what was stated.
//
// The number written is the number chunked at: no bytes-per-token ratio, no safety margin.
// It is asserted against an endpoint that would have answered LOUDLY — its metadata states
// a window — so the pin also says the rung outranks the ladder rather than merely agreeing
// with it, and the endpoint is asked NOTHING: `seen()` is empty, which is what "the first
// rung, so nothing below it is even asked" means in requests rather than in prose.
func TestABoundPerRole_TheOperatorsTokenBoundIsSpentAtTheCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_TheOperatorsTokenBoundIsSpentAtTheCeiling")()
	t.Setenv("OPENAI_API_KEY", "test")
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 8192, window: 8192}
	base := e.start(t)
	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: base, Model: "asked"})
	require.NoError(t, err)

	const stated = 1382
	e.reset()
	bound := deriveInputBound(&VectorIndexConfig{
		Embedder: emb, Model: "asked", BaseURL: base, Provider: "openai", MaxInputTokens: stated}, 0)

	assert.Equal(t, stated, bound.MaxBytes,
		"the operator stated %d TOKENS and the bound is not that many bytes; a ratio or a margin was applied",
		stated)
	assert.Equal(t, llm.InputSourceConfig, bound.Source)
	assert.Equal(t, stated, bound.Tokens,
		"a token limit was stated, so the log line must be able to report it")
	assert.Empty(t, e.seen(),
		"the endpoint was asked something although the operator had already answered")

	// And it is not the old key wearing a new name. The removed conversion is restated
	// here rather than named, because what the pin must be red against is its RESULT: a
	// wiring that still multiplied would land on this number and nowhere near `stated`.
	statedF := float64(stated)
	removedConversion := int(statedF * 3.0 * 0.9)
	assert.NotEqual(t, removedConversion, bound.MaxBytes,
		"the bound is the ratio's product, so charsPerToken and the margin survive somewhere")
}

// TestABoundPerRole_AnAcceptedWidthIsUsedUnchanged is §4's third pin, second half, and §2's
// whole decision.
//
// The endpoint accepts everything it is sent — no metadata, no refusal, ever — so the
// ladder reaches the probe and the probe is TAKEN. What the pin holds is that the width it
// took is the width the store chunks at, unreduced, and that a project indexes over it with
// NOTHING NARROWED: the narrowing exists for a refusal, and there was none.
//
// `refusedCount()` is the assertion that matters. A conservative width — one chosen to be
// safe against a backend that might have truncated — would index just as green, so a pin
// that only checked readiness would pass under the design this item rejected.
func TestABoundPerRole_AnAcceptedWidthIsUsedUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_AnAcceptedWidthIsUsedUnchanged")()
	// bytesPerToken 4 and a large context: every probe and every chunk is accepted.
	e := &askEndpoint{bytesPerToken: 4, maxTokens: 1 << 20}
	files := map[string]string{"a.md": plainDoc("alpha", 3, 40), "b.md": plainDoc("beta", 2, 30)}
	s, bound := askedStore(t, e, files)

	require.Equal(t, llm.InputSourceAccepted, bound.Source,
		"this fixture is meant to reach the probe and have it accepted; it did not")
	assert.Equal(t, boundBytes(llm.RestingInputTokens()), bound.MaxBytes,
		"the accepted width is the size the probe asked about, and it is adopted whole")
	// The probe asks at the RESTING width, and an accepted width above the constant the
	// probe used to ask about is used: `fallbackMaxTokens = 2048` is gone, and the size the
	// endpoint took is the widest limit the repository documents — the published table's
	// own figure, derived and not restated (reports/progress/2026-09-05-where-the-width-starts.md §1).
	tableWidest, ok := llm.ManagedEmbedderInput("text-embedding-3-large")
	require.True(t, ok)
	require.Equal(t, tableWidest, llm.RestingInputTokens(),
		"the resting width is not the widest figure in the published table")
	require.Greater(t, bound.MaxBytes, 2048,
		"the accepted width is no wider than the constant the probe used to ask about, so an "+
			"endpoint that takes more was never asked to")
	assert.Equal(t, bound.MaxBytes, s.vectorMaxBytes())

	indexes(t, s, files)
	assert.Zero(t, e.refusedCount(),
		"a width the endpoint accepted produced a refusal: something narrowed it")
}
