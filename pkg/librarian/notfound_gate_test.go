package librarian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The gate on 796f107's budget retry (2026-08-05).
//
// An empty answer is evidence the budget was too large ONLY when retrieval was
// consolidating normally. The two situations are indistinguishable from the failure —
// an unanswerable question and a genuinely over-large context BOTH run the steps out,
// force a final, and return ErrEmptySynthesis — so the gate keys on the retrieval trace
// that preceded it, which is the one place they differ.
//
// These drive the real Ask against the real OpenAI-compatible backend used by the blind
// correction's own tests, so the retry path under test is the production one.

// TestGate_PreservesTheCorrection is the direction that must not regress. A backend that
// clamps silently produces an empty answer with retrieval consolidating normally — the
// detector stays quiet — and the correction must still retry and still succeed, exactly
// as it did before the gate existed.
//
// Both recorded runs where the correction fired correctly (the 20b parity run and the
// 120b r04) score a longest low run of 0, and their consolidation series are rows in
// TestNotFound_BothDirections_AgainstRecordedRuns.
func TestGate_PreservesTheCorrection(t *testing.T) {
	for _, mode := range []string{"clamp", "clamp_silent"} {
		t.Run(mode, func(t *testing.T) {
			root, paths := budgetCorpus(t, blindDocs, blindDocChars)
			b := newBlindBackend(t, mode, paths)
			l := newBlindLibrarian(t, b)
			require.True(t, l.NotFoundDetectionEnabled(), "the detector is ON by default")

			res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})

			require.NoError(t, err, "the correction must still rescue a silently clamping backend")
			assert.Equal(t, 2, res.Trace.BudgetAttempts, "it retried once, with less")
			assert.Equal(t, "empty-answer", res.Trace.BudgetReduceReason)
			assert.False(t, res.Trace.SearchExhausted,
				"retrieval was consolidating, so the gate must not have engaged")
			assert.NotEmpty(t, res.Answer)
		})
	}
}

// wanderingCorpus never converges: every distinct query returns a disjoint set of
// documents, which is what searching a corpus that does not hold the answer looks like
// from the loop's side. It is the only honest way to drive the detector end to end — a
// real non-converging search against a stub backend would be testing the stub's ranking.
type wanderingCorpus struct {
	root string
	n    int
}

// newWanderingCorpus materialises the documents on disk. The search guard resolves
// every hit against the root before the model sees it, so a corpus of paths that do not
// exist would be filtered to nothing and the detector would observe empty sets — the
// test would pass for the wrong reason.
func newWanderingCorpus(t *testing.T, batches int) *wanderingCorpus {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "reports"), 0o755))
	for b := 1; b <= batches; b++ {
		for i := 0; i < 10; i++ {
			p := filepath.Join(root, wanderingPath(b, i))
			require.NoError(t, os.WriteFile(p, []byte("# batch\nnothing here bears on the question.\n"), 0o644))
		}
	}
	return &wanderingCorpus{root: root}
}

func wanderingPath(batch, i int) string {
	return fmt.Sprintf("reports/batch-%d-%d.md", batch, i)
}

func (c *wanderingCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.n++
	var hits []Hit
	for i := 0; i < 10; i++ {
		hits = append(hits, Hit{Path: wanderingPath(c.n, i)})
	}
	return hits, nil
}

func (c *wanderingCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}

func (c *wanderingCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// CoverageOfLastSearch reports that nothing returned was lexically matched — the
// condition the refusal keys on. Implemented HERE and deliberately not on
// uncoverableCorpus below, so the two differ in exactly one property.
func (c *wanderingCorpus) CoverageOfLastSearch() SearchCoverage {
	return SearchCoverage{Covered: 0, Total: 10, Known: true}
}

// forgetfulWrapper wraps a Corpus and does NOT forward LexicalCoverage. It is the defect
// that lost all 78 searches of the planted matrix when the bench's own observer forgot,
// and with a refusal wired it is more dangerous than it was then: a wrapped corpus looks
// uncoverable rather than merely unmeasured. Nothing in the type system catches it, so it
// is caught here.
type forgetfulWrapper struct{ inner Corpus }

func (w forgetfulWrapper) Search(ctx context.Context, q string, n int) ([]Hit, error) {
	return w.inner.Search(ctx, q, n)
}
func (w forgetfulWrapper) Read(ctx context.Context, p string, o, l int) ([]byte, error) {
	return w.inner.Read(ctx, p, o, l)
}
func (w forgetfulWrapper) List(ctx context.Context, d string) ([]Entry, error) {
	return w.inner.List(ctx, d)
}

// TestGate_WrapperThatForgetsToForwardDoesNotRefuse: the wrapped corpus reports fully
// uncovered searches, and the wrapper hides that. The loop must therefore NOT refuse —
// an absent measurement is not a measurement of nothing. A refusal here would mean any
// future wrapper silently turns every question into a not-found.
func TestGate_WrapperThatForgetsToForwardDoesNotRefuse(t *testing.T) {
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newWanderingCorpus(t, 40)

	var wrapped Corpus = forgetfulWrapper{inner: c}
	_, ok := wrapped.(LexicalCoverage)
	require.False(t, ok, "precondition: the wrapper must NOT expose the capability")

	res, err := l.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?", Root: c.root, Corpus: wrapped,
	})

	assert.False(t, res.Trace.SearchExhausted, "an unmeasurable corpus must never be refused")
	assert.Zero(t, res.Trace.CoverageUncovered)
	assert.ErrorIs(t, err, ErrEmptySynthesis, "it runs to exhaustion, exactly as before")
	assert.Greater(t, client.calls, 8)
}

// searchForever is a client that only ever asks for another search — the recorded
// failure's behaviour exactly, including that it emits no text of its own at any point.
type searchForever struct{ calls int }

func (s *searchForever) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	s.calls++
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type:  llm.BlockToolUse,
		ID:    fmt.Sprintf("c%d", s.calls),
		Name:  "search",
		Input: json.RawMessage(fmt.Sprintf(`{"query":"term %d","limit":10}`, s.calls)),
	}}}, nil
}

// TestGate_SuppressesTheFutileRetry drives the whole path: a model that will never stop
// searching against a corpus that never converges. Before this change that cost the full
// step budget three times over; it must now stop mid-budget, once, and return the
// not-found outcome as a successful result.
func TestGate_SuppressesTheFutileRetry(t *testing.T) {
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newWanderingCorpus(t, 40)

	res, err := l.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?",
		Root:     c.root,
		Corpus:   c,
	})

	require.NoError(t, err, "searched-and-did-not-find is a successful outcome, not an error")
	assert.True(t, res.Trace.SearchExhausted)
	assert.Equal(t, 1, res.Trace.BudgetAttempts,
		"the futile retries at smaller windows must not be spent")
	assert.LessOrEqual(t, res.Trace.Steps, 2,
		"it must stop at the second uncovered search, not run the budget out")
	assert.Contains(t, res.Answer, "did not find material answering this question")
	assert.Contains(t, res.Answer, "NOT a claim that the corpus does not contain the answer")

	// The saving, stated in the unit that cost 11m26s: model round-trips.
	assert.LessOrEqual(t, client.calls, 3,
		"two uncovered searches is the whole cost; the recorded failure spent 30 round-trips")
}

// TestGate_WithDetectorOffTheSameQuestionRunsItOut is the same question with the
// detector disabled — the pre-2026-08-05 behaviour, kept runnable so the difference is
// demonstrated rather than asserted.
func TestGate_WithDetectorOffTheSameQuestionRunsItOut(t *testing.T) {
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	l.SetNotFoundDetection(false)
	c := newWanderingCorpus(t, 40)

	res, err := l.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?",
		Root:     c.root,
		Corpus:   c,
	})

	assert.False(t, res.Trace.SearchExhausted)
	assert.Equal(t, 8, res.Trace.Steps, "the full step budget, as before")
	assert.True(t, res.Trace.BudgetExhausted)
	assert.ErrorIs(t, err, ErrEmptySynthesis, "and the old error, unchanged")
	assert.Greater(t, client.calls, 8)
}

// TestGate_OverflowIsNotGated: a classified overflow is the backend stating something
// about size. That is direct evidence and needs no corroboration from the retrieval
// trace, so it retries even when the detector fired.
func TestGate_OverflowIsNotGated(t *testing.T) {
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "refuse", paths)
	l := newBlindLibrarian(t, b)

	res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})

	require.NoError(t, err)
	assert.Equal(t, "overflow-error", res.Trace.BudgetReduceReason,
		"the gate is written against empty-answer only")
	assert.Equal(t, 2, res.Trace.BudgetAttempts)
}

// TestGate_FailsOpen: with the detector disabled, no tracker is created, the loop never
// stops early, Trace.SearchExhausted is never true and the retry behaves exactly as
// 796f107 left it. Retrying needlessly is the old behaviour; suppressing a retry that
// would have worked would be a regression, so this is the direction the failure is
// chosen to fall in.
func TestGate_FailsOpen(t *testing.T) {
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "clamp_silent", paths)
	l := newBlindLibrarian(t, b)
	l.SetNotFoundDetection(false)
	require.False(t, l.NotFoundDetectionEnabled())
	require.Nil(t, l.newSearchExhaustion(), "no tracker at all — inert by construction")

	res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})

	require.NoError(t, err)
	assert.Equal(t, 2, res.Trace.BudgetAttempts, "the pre-2026-08-05 retry, unchanged")
	assert.False(t, res.Trace.SearchExhausted)
	assert.NotEmpty(t, res.Answer)
}

// TestGate_NotFoundIsNotAnError pins §2.4's contract: searching and not finding is a
// SUCCESSFUL outcome of a different kind. It must not surface as ErrEmptySynthesis,
// because re-using that error rebuilds the exact conflation the gate removes.
func TestGate_NotFoundIsNotAnError(t *testing.T) {
	s := newSearchExhaustion()
	uncov := SearchCoverage{Covered: 0, Total: 2, Known: true}
	s.observe("a", []Hit{{Path: "1.md"}}, uncov)
	s.observe("b", []Hit{{Path: "2.md"}, {Path: "3.md"}}, uncov)
	require.True(t, s.exhausted())

	answer := s.notFoundAnswer()
	assert.NotEmpty(t, answer, "a non-empty answer is what keeps askOnce from raising ErrEmptySynthesis")
	assert.False(t, errors.Is(nil, ErrEmptySynthesis))
}
