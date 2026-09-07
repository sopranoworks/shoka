package librarian

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The rerank endpoint's own passage bound (2026-09-05, librarian.rerank_input_tokens).
//
// A passage is a chunk's own text, and a chunk was cut at the bound derived from the
// EMBEDDING endpoint — so until this key existed the reranker's request size was one model's
// limit applied to a different model. These hold that the bound is the rerank client's when
// it is set, and that absent still means absent.
//
// The key was spelled `rerank_input_bytes` when this file was written, later the same day.
// It is in TOKENS now and reached by the CEILING — a passage of at most N bytes is at most
// N tokens — so every assertion below claims exactly what it claimed then, with the bound
// read as a token count and spent as a byte count. That the two coincide IS the ceiling,
// and TestABoundPerRole_ARerankPassageIsCutToTheBound is where it is pinned.

// rerankSent returns the one document each request carried, in call order.
func rerankSent(s *rerankServer) []string {
	out := make([]string, 0, len(s.bodies))
	for _, b := range s.bodies {
		if docs, ok := b["documents"].([]any); ok && len(docs) == 1 {
			if text, ok := docs[0].(string); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

// TestABoundPerRole_AnUnsetRerankBoundSendsThePassageWhole is the half that says nothing
// changed for anybody. Every deployment today has no such key, and a long passage must
// arrive at the endpoint entire.
func TestABoundPerRole_AnUnsetRerankBoundSendsThePassageWhole(t *testing.T) {
	s := newRerankServer(t)
	long := strings.Repeat("ordinary words to fill a passage out. ", 200)
	s.scores[long] = 0.5

	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
	scores, err := ce.Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err)
	require.Len(t, scores, 1)

	sent := rerankSent(s)
	require.NotEmpty(t, sent)
	for i, got := range sent {
		assert.Equal(t, long, got, "request %d did not carry the whole passage", i+1)
	}
}

// TestABoundPerRole_ARerankPassageIsCutToTheBound is §4's first pin for this role, and it
// is where "N tokens sends at most N bytes" is asserted in the bytes rather than in prose.
//
// What is asserted is the bytes that LEFT — not a field on the client — because the claim
// is about what the endpoint is sent. Three parts: no request exceeds the bound, which for
// a bound of 100 TOKENS means no more than 100 BYTES; what was sent is a PREFIX of the
// passage, so the beginning (where a chunk's heading and its topical anchor are) is what
// survives; and every request is valid UTF-8, because half a rune is not text and an
// endpoint tokenises bytes.
//
// The fixture is multi-byte on purpose and that matters twice here: it puts the cut inside
// a rune, and it makes the ceiling BITE. 100 tokens of this text is far more than 100
// bytes of it, so a ratio-based conversion would send several times the bound and fail the
// length assertion — which is the break §4 asks for, held by a pin rather than by a diff.
func TestABoundPerRole_ARerankPassageIsCutToTheBound(t *testing.T) {
	s := newRerankServer(t)
	// Multi-byte, so a naive byte cut would land mid-rune: the bound is chosen to fall
	// inside a three-byte rune and the pin refuses a fixture where it does not.
	long := strings.Repeat("日本語の文がここに続きます。", 200)
	const bound = 100
	require.Greater(t, len(long), bound)
	require.False(t, utf8.RuneStart(long[bound]),
		"this fixture must put the bound inside a rune, or it proves nothing about rune boundaries")

	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "", PassageTokens(bound))
	_, err := ce.Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err)

	sent := rerankSent(s)
	require.NotEmpty(t, sent)
	for i, got := range sent {
		assert.LessOrEqual(t, len(got), bound,
			"request %d carried %d bytes against a bound of %d", i+1, len(got), bound)
		assert.True(t, strings.HasPrefix(long, got),
			"request %d did not carry a prefix of the passage", i+1)
	}

	// The rune property is asserted on what the CUT produced, not on what arrived.
	//
	// Found by breaking it (2026-09-05): an assertion on the wire cannot see a mid-rune
	// cut at all, because encoding/json replaces every invalid byte with U+FFFD, so a
	// raw byte cut reaches the endpoint as valid UTF-8 that is three bytes LONGER than
	// the bound. The length assertion above caught that break; the UTF-8 one could not
	// have caught anything, so it is made here where the bytes are still the bytes.
	//
	// It is also what the rune walk is FOR, stated correctly: not protocol safety — the
	// transport would have sanitised it — but not handing the endpoint a corrupted last
	// character in place of a whole one.
	cut := (&HTTPCrossEncoder{maxTokens: bound}).bound(long)
	assert.True(t, utf8.ValidString(cut), "the cut left a partial rune")
	assert.LessOrEqual(t, len(cut), bound)
	assert.Greater(t, len(cut), bound-4, "the cut gave up more than one rune of room")
	assert.True(t, strings.HasPrefix(long, cut))
}

// TestABoundPerRole_APassageWithinTheBoundIsUntouched: the bound cuts what exceeds it and
// nothing else. A rule that trimmed every passage would pass the pin above.
func TestABoundPerRole_APassageWithinTheBoundIsUntouched(t *testing.T) {
	s := newRerankServer(t)
	short := "a passage well inside any bound"
	s.scores[short] = 0.25

	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "", PassageTokens(4096))
	scores, err := ce.Rerank(context.Background(), "q", []string{short})
	require.NoError(t, err)
	require.Len(t, scores, 1)
	assert.Equal(t, 0.25, scores[0],
		"the score came back 0, which is what the server answers for text it does not recognise")
	for i, got := range rerankSent(s) {
		assert.Equal(t, short, got, "request %d altered a passage that already fitted", i+1)
	}
}

// TestABoundPerRole_TheVerificationReReadsWhatWasSent guards the one place bounding could
// have broken something real: Rerank re-scores passage 1 to detect a judge evaluating
// pairs in company, and it compares on exact bits. Re-reading the WHOLE passage after
// having sent a bounded one would compare two different pairs and report
// ErrJudgeNotReproducible on a judge that is behaving perfectly.
func TestABoundPerRole_TheVerificationReReadsWhatWasSent(t *testing.T) {
	s := newRerankServer(t)
	long := strings.Repeat("alpha beta gamma delta ", 100)
	const bound = 64
	s.scores[long[:bound]] = 0.75
	s.scores[long] = 0.11 // a DIFFERENT score for the whole passage

	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "", PassageTokens(bound))
	scores, err := ce.Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err, "the verification re-read a pair that was never sent")
	require.Len(t, scores, 1)
	assert.Equal(t, 0.75, scores[0])
}
