package librarian

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// windowClient is a client that reports a window, and can change what it reports
// between calls — which is exactly what a local runtime does when the model goes
// from unloaded to loaded.
type windowClient struct {
	rerankClient
	windows []struct {
		tokens int
		source string
	}
	n int
}

func (c *windowClient) ContextWindow(context.Context) (int, string, error) {
	i := c.n
	if i >= len(c.windows) {
		i = len(c.windows) - 1
	}
	c.n++
	if i < 0 {
		return 0, llm.WindowSourceFallback, errors.New("nothing reported")
	}
	return c.windows[i].tokens, c.windows[i].source, nil
}

func newWindowClient(pairs ...[2]any) *windowClient {
	c := &windowClient{}
	for _, p := range pairs {
		c.windows = append(c.windows, struct {
			tokens int
			source string
		}{p[0].(int), p[1].(string)})
	}
	return c
}

// TestCeilingBudgetCannotSelfCorrectUpward pins the defect the 2026-08-04
// investigation found. window.go used to justify clamping an unloaded model's
// window to the 4,096 floor by saying "let the error oracle raise it on evidence".
// It cannot: `corrected` is only ever set by NoteOverflow, and a budget that is too
// SMALL refuses long before anything overflows, so no evidence is ever produced.
//
// This test does not assert the fix. It asserts the mechanism, so the false
// justification cannot come back.
func TestCeilingBudgetCannotSelfCorrectUpward(t *testing.T) {
	l := New(newWindowClient([2]any{4096, llm.WindowSourceCeiling}), 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())

	w := l.currentWindow()
	require.Equal(t, 4096, w.tokens)
	require.Equal(t, SourceCeiling, w.source)

	// The ONLY upward path is a backend overflow error, and it can only ever
	// narrow: NoteOverflow sets `corrected`, and a 4,096-token budget refuses
	// rather than overflowing, so this is never called with a larger number in
	// practice. Demonstrate the asymmetry directly.
	l.NoteOverflow(l.Fingerprint(), 2048)
	assert.Equal(t, 2048, l.currentWindow().tokens, "an overflow narrows")

	// Nothing in the type can widen it back except a fresh derivation or the
	// operator override — which is precisely why a provisional derivation must be
	// retried rather than trusted for the life of the process.
	assert.Equal(t, SourceCorrected, l.currentWindow().source)
}

// TestProvisionalWindowIsRederivedOnceTheRunnerIsLoaded is the fix. A local
// runtime reports nothing useful for a model it has not loaded, so the first
// derivation lands on the clamped ceiling; the model becomes resident the moment
// the first chat call is made, and the second derivation gets the real number.
func TestProvisionalWindowIsRederivedOnceTheRunnerIsLoaded(t *testing.T) {
	c := newWindowClient(
		[2]any{4096, llm.WindowSourceCeiling}, // not resident yet
		[2]any{65536, llm.WindowSourceAPI},    // resident after the first call
	)
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())
	require.Equal(t, SourceCeiling, l.currentWindow().source)

	got, ok := l.refreshProvisionalWindow(context.Background())
	require.True(t, ok, "a provisional window must be retried")
	assert.Equal(t, 65536, got.tokens)
	assert.Equal(t, SourceAPI, got.source)
	assert.Equal(t, 65536, l.currentWindow().tokens, "and installed")
}

// A window the backend actually stated for the running configuration is NOT
// provisional and must not be re-derived — re-deriving an authoritative value
// spends two HTTP calls to learn nothing.
func TestAuthoritativeWindowIsNotRederived(t *testing.T) {
	c := newWindowClient([2]any{65536, llm.WindowSourceAPI}, [2]any{4096, llm.WindowSourceCeiling})
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())
	require.Equal(t, SourceAPI, l.currentWindow().source)

	_, ok := l.refreshProvisionalWindow(context.Background())
	assert.False(t, ok, "nothing to improve")
	assert.Equal(t, 1, c.n, "no second derivation call")
	assert.Equal(t, 65536, l.currentWindow().tokens)
}

// An operator's explicit statement outranks everything and is never refreshed away.
func TestConfiguredWindowIsNeverRefreshed(t *testing.T) {
	c := newWindowClient([2]any{4096, llm.WindowSourceCeiling}, [2]any{65536, llm.WindowSourceAPI})
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.SetContextWindow(32000, "m")
	_, ok := l.refreshProvisionalWindow(context.Background())
	assert.False(t, ok)
	assert.Equal(t, 32000, l.currentWindow().tokens)
	assert.Equal(t, SourceConfigured, l.currentWindow().source)
}

// A refresh that still cannot determine the window leaves the provisional value in
// place. It must never widen on a guess, and it must not narrow either.
func TestRefreshThatLearnsNothingChangesNothing(t *testing.T) {
	c := newWindowClient([2]any{4096, llm.WindowSourceCeiling}, [2]any{4096, llm.WindowSourceCeiling})
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())

	_, ok := l.refreshProvisionalWindow(context.Background())
	assert.False(t, ok, "the same provisional answer is not an improvement")
	assert.Equal(t, 4096, l.currentWindow().tokens)
	assert.Equal(t, SourceCeiling, l.currentWindow().source)
}

// A backend correction outranks a re-derivation: a number the backend stated about
// itself must not be overwritten by one we went looking for.
func TestCorrectionOutranksRefresh(t *testing.T) {
	c := newWindowClient([2]any{4096, llm.WindowSourceCeiling}, [2]any{65536, llm.WindowSourceAPI})
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())
	l.NoteOverflow(l.Fingerprint(), 8192)

	_, ok := l.refreshProvisionalWindow(context.Background())
	assert.False(t, ok, "a corrected window is not provisional")
	assert.Equal(t, 8192, l.currentWindow().tokens)
}

// answeringWindowClient reports a window that improves once the runner is loaded,
// and answers any chat call with a plain final answer.
type answeringWindowClient struct{ windowClient }

func (c *answeringWindowClient) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	return llm.Message{Role: llm.RoleAssistant,
		Content: []llm.Block{{Type: llm.BlockText, Text: "the answer"}}}, nil
}

// TestAsk_RebuildsTheBudgetOnceTheRunnerIsLoaded is the fix end to end, through
// Ask. The window is derived while the model is unloaded, so it starts on the
// clamped placeholder; the query's own first round-trip loads the runner, and the
// budget the run reports must be the real one, not the placeholder.
func TestAsk_RebuildsTheBudgetOnceTheRunnerIsLoaded(t *testing.T) {
	c := &answeringWindowClient{}
	c.windows = []struct {
		tokens int
		source string
	}{
		{4096, llm.WindowSourceCeiling}, // startup: model not resident
		{4096, llm.WindowSourceCeiling}, // still not resident at Ask time
		{65536, llm.WindowSourceAPI},    // the first round-trip loaded it
	}
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())
	require.Equal(t, SourceCeiling, l.currentWindow().source)

	res, err := l.Ask(context.Background(), Request{Question: "q", Root: t.TempDir()})
	require.NoError(t, err)
	assert.Equal(t, 65536, res.Trace.BudgetTokens,
		"the run must not spend its life on a window taken before the model existed")
	assert.Equal(t, SourceAPI, res.Trace.BudgetSource)
}

// The authoritative case costs nothing extra: no re-derivation at Ask time and
// none inside the loop.
func TestAsk_AuthoritativeWindowIsNotRederivedPerQuery(t *testing.T) {
	c := &answeringWindowClient{}
	c.windows = []struct {
		tokens int
		source string
	}{{65536, llm.WindowSourceAPI}}
	l := New(c, 4)
	l.SetFingerprint(Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: "http://localhost:11434/v1", Model: "m"})
	l.DeriveWindow(context.Background())

	_, err := l.Ask(context.Background(), Request{Question: "q", Root: t.TempDir()})
	require.NoError(t, err)
	assert.Equal(t, 1, c.n, "one derivation at startup and no more")
}
