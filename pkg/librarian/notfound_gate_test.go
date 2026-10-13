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
	"github.com/sopranoworks/shoka/pkg/testspan"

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
	defer testspan.Open(t, testspan.Assert, "TestGate_PreservesTheCorrection")()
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

// CoverageOfLastSearch reports that nothing returned was lexically matched — which used
// to be the condition the refusal keyed on, and is now an observation nothing reads. It
// stays because these tests exist to show that it changes NOTHING.
func (c *wanderingCorpus) CoverageOfLastSearch() SearchCoverage {
	return SearchCoverage{Covered: 0, Total: 10, Known: true}
}

// barrenCorpus returns nothing, ever. It is the condition the outcome now keys on: both
// halves of retrieval came back empty, so the loop was given nothing to read.
//
// It is deliberately NOT wanderingCorpus with the coverage changed. The difference between
// the two fixtures is the whole of the 2026-09-09 change: wandering keeps handing over ten
// documents nobody can match a query term in, and it is answered; barren hands over
// nothing, and only that is stated.
type barrenCorpus struct {
	root string
	n    int
}

func newBarrenCorpus(t *testing.T) *barrenCorpus {
	t.Helper()
	return &barrenCorpus{root: t.TempDir()}
}

func (c *barrenCorpus) Search(context.Context, string, int) ([]Hit, error) {
	c.n++
	return nil, nil
}
func (c *barrenCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *barrenCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// CoverageOfLastSearch reports the query's terms as FULLY PRESENT. A corpus that holds
// every word of the question and returns no document is exactly the case a statistic over
// terms cannot see, and the outcome below is reached without consulting it.
func (c *barrenCorpus) CoverageOfLastSearch() SearchCoverage {
	return SearchCoverage{Covered: 10, Total: 10, Known: true}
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
// uncovered searches, and the wrapper hides that. RE-PINNED 2026-09-09 — the hazard it was
// written for is gone with the predicate, and what it asserts now is that it is gone:
// forwarding or forgetting the capability changes NOTHING about whether the loop stops,
// because nothing reads it. What the wrapper does still change is the observation, which
// must record "unmeasurable" and never "found nothing".
func TestGate_WrapperThatForgetsToForwardDoesNotRefuse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_WrapperThatForgetsToForwardDoesNotRefuse")()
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
	assert.ErrorIs(t, err, ErrEmptySynthesis, "it runs to exhaustion, exactly as before")
	assert.Greater(t, client.calls, 8)
	require.NotEmpty(t, res.Trace.Coverage)
	for i, cv := range res.Trace.Coverage {
		assert.False(t, cv.Known, "search %d must record UNMEASURABLE, never zero", i)
	}

	// The same corpus WITHOUT the wrapper: the capability is forwarded, every search is
	// measured as holding none of the query's terms, and the loop does exactly the same
	// thing. That is the deletion, asserted as an equality rather than argued.
	client2 := &searchForever{}
	l2 := New(client2, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c2 := newWanderingCorpus(t, 40)
	res2, err2 := l2.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?", Root: c2.root, Corpus: c2,
	})
	assert.False(t, res2.Trace.SearchExhausted)
	assert.ErrorIs(t, err2, ErrEmptySynthesis)
	assert.Equal(t, res.Trace.Steps, res2.Trace.Steps,
		"measured or not, the loop takes the same number of steps")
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
// searching against a corpus that returns NOTHING. Before 2026-08-05 that cost the full
// step budget three times over; it stops mid-budget, once, and returns the statement as a
// successful result.
//
// RE-PINNED 2026-09-09. It used to run against wanderingCorpus — ten documents per search,
// every one of them reporting no query term present — and stop "at the second uncovered
// search". That is the exact shape 2026-09-09 measured being declined over a corpus about
// its own subject. The saving is kept and the condition is now emptiness: two searches that
// offered nothing, and the loop has read what there is.
func TestGate_SuppressesTheFutileRetry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_SuppressesTheFutileRetry")()
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newBarrenCorpus(t)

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
		"two empty searches is the run; it must not spend the budget")
	assert.Equal(t, 2, c.n, "and it stopped the corpus being asked a third time")
	assert.Contains(t, res.Answer, "did not find material answering this question")
	assert.Contains(t, res.Answer, "NOT a claim that the corpus does not contain the answer")
	assert.Contains(t, res.Answer, `"term 1"`, "the reader is told what was searched")
	assert.Contains(t, res.Answer, `"term 2"`)

	// And the coverage says the corpus holds every word of the query. The outcome was
	// reached without reading it, which is the point of the fixture.
	require.Len(t, res.Trace.Coverage, 2)
	for _, cv := range res.Trace.Coverage {
		assert.Equal(t, cv.Total, cv.Covered)
	}

	// The saving, stated in the unit that cost 11m26s: model round-trips. TWO, exactly —
	// one per search, and no third. **The backend is not asked**, which is §2.4's rule: a
	// forced final over an empty transcript is the failure this whole line of work began
	// with, and asking a model to write from nothing is how a fabrication gets written.
	assert.Equal(t, 2, client.calls,
		"the backend was asked a third time, so something synthesised from an empty "+
			"transcript; the recorded failure spent 30 round-trips")
	assert.False(t, res.Trace.ForcedFinal, "no forced final ran")
	assert.Zero(t, res.Trace.DistinctDocs, "nothing was admitted, which is why nothing was asked")
}

// TestGate_OneEmptySearchIsNotEnough is emptyRun, at the loop. A phrasing that returns
// nothing is one observation about that phrasing (2026-09-08 §2.3: on
// `nf-adjacent-cluster` the second phrasing returned nothing and the third returned eight
// documents never seen before), so one empty search must not stop anything.
func TestGate_OneEmptySearchIsNotEnough(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_OneEmptySearchIsNotEnough")()
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := &recoveringCorpus{wandering: newWanderingCorpus(t, 40)}

	res, err := l.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?", Root: c.wandering.root, Corpus: c,
	})

	assert.False(t, res.Trace.SearchExhausted,
		"the search after the empty one returned eight documents nobody had seen")
	assert.ErrorIs(t, err, ErrEmptySynthesis, "so it runs its steps out, as it should")
	assert.Greater(t, c.wandering.n, 2, "and it kept searching")
}

// recoveringCorpus returns nothing for its FIRST search and then behaves like
// wanderingCorpus. It is the measured `nf-adjacent-cluster` shape.
type recoveringCorpus struct {
	wandering *wanderingCorpus
	calls     int
}

func (c *recoveringCorpus) Search(ctx context.Context, q string, n int) ([]Hit, error) {
	c.calls++
	if c.calls == 1 {
		return nil, nil
	}
	return c.wandering.Search(ctx, q, n)
}
func (c *recoveringCorpus) Read(ctx context.Context, p string, o, l int) ([]byte, error) {
	return c.wandering.Read(ctx, p, o, l)
}
func (c *recoveringCorpus) List(ctx context.Context, d string) ([]Entry, error) {
	return c.wandering.List(ctx, d)
}

// TestGate_WithDetectorOffTheSameQuestionRunsItOut is the same question with the outcome
// disabled — the pre-2026-08-05 behaviour, kept runnable so the difference is demonstrated
// rather than asserted. It must NOT route an empty transcript into a forced final: the off
// path carries on searching, which is what "runs its steps out" has always meant here.
func TestGate_WithDetectorOffTheSameQuestionRunsItOut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_WithDetectorOffTheSameQuestionRunsItOut")()
	client := &searchForever{}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	l.SetNotFoundDetection(false)
	c := newBarrenCorpus(t)

	res, err := l.Ask(context.Background(), Request{
		Question: "how is this deployed on kubernetes?",
		Root:     c.root,
		Corpus:   c,
	})

	assert.False(t, res.Trace.SearchExhausted)
	assert.Equal(t, 8, res.Trace.Steps, "the full step budget, as before")
	assert.Equal(t, 8, c.n, "every search was made; nothing stopped it")
	assert.True(t, res.Trace.BudgetExhausted)
	assert.ErrorIs(t, err, ErrEmptySynthesis, "and the old error, unchanged")
	assert.Greater(t, client.calls, 8)
}

// TestGate_OverflowIsNotGated: a classified overflow is the backend stating something
// about size. That is direct evidence and needs no corroboration from the retrieval
// trace, so it retries even when the detector fired.
func TestGate_OverflowIsNotGated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_OverflowIsNotGated")()
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "refuse", paths)
	l := newBlindLibrarian(t, b)

	res, err := l.Ask(context.Background(), Request{Question: "who selects the Handler?", Root: root})

	require.NoError(t, err)
	assert.Equal(t, "overflow-error", res.Trace.BudgetReduceReason,
		"the gate is written against empty-answer only")
	assert.Equal(t, 2, res.Trace.BudgetAttempts)
}

// TestGate_FailsOpen: with the outcome disabled, the loop never stops on an empty
// retrieval, Trace.SearchExhausted is never true and the retry behaves exactly as 796f107
// left it. Retrying needlessly is the old behaviour; suppressing a retry that would have
// worked would be a regression, so this is the direction the failure is chosen to fall in.
//
// The `newSearchExhaustion` assertion it used to carry — "no tracker at all, inert by
// construction" — went with the type on 2026-09-09; there is no tracker to withhold, and
// what the switch withholds now is the loop's arm.
func TestGate_FailsOpen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_FailsOpen")()
	root, paths := budgetCorpus(t, blindDocs, blindDocChars)
	b := newBlindBackend(t, "clamp_silent", paths)
	l := newBlindLibrarian(t, b)
	l.SetNotFoundDetection(false)
	require.False(t, l.NotFoundDetectionEnabled())
	require.False(t, l.NotFoundOutcomeEnabled(), "and the loop reads the same fact")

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
	defer testspan.Open(t, testspan.Assert, "TestGate_NotFoundIsNotAnError")()
	answer := notFoundAnswer([]ToolCall{{Tool: "search", Path: "a"}, {Tool: "search", Path: "b"}}, NewProvenance())
	assert.NotEmpty(t, answer, "a non-empty answer is what keeps askOnce from raising ErrEmptySynthesis")
	assert.False(t, errors.Is(nil, ErrEmptySynthesis))
}

// mixedCorpus returns fresh documents for its first `withDocs` searches and nothing after
// that. It is `y2`'s measured shape, 2026-09-09: five searches, three of which returned
// twenty documents and two of which were a bare word this corpus does not hold.
type mixedCorpus struct {
	root     string
	withDocs int
	n        int
}

func newMixedCorpus(t *testing.T, withDocs, batches int) *mixedCorpus {
	t.Helper()
	c := newWanderingCorpus(t, batches)
	return &mixedCorpus{root: c.root, withDocs: withDocs}
}

func (c *mixedCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.n++
	if c.n > c.withDocs {
		return nil, nil
	}
	var hits []Hit
	for i := 0; i < 10; i++ {
		hits = append(hits, Hit{Path: wanderingPath(c.n, i)})
	}
	return hits, nil
}
func (c *mixedCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *mixedCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// CoverageOfLastSearch reports NO term of the query present — the reading that declined y2
// twice, on `Covered == 0`, with twenty rows already in hand from three other searches.
func (c *mixedCorpus) CoverageOfLastSearch() SearchCoverage {
	return SearchCoverage{Covered: 0, Total: 1, Known: true}
}

// TestGate_AnAbsentWordAmongSearchesThatReturnedDocumentsDoesNotDecline is `y2` (2026-09-09),
// at the unit that produced it.
//
// The model decomposes a question into single words, so a query whose word the corpus does
// not hold is a fact about the QUERY. y2 issued five searches, two of them the bare word
// `librarian` — df 0 over 425 documents — and three that returned twenty documents each. The
// deleted predicate declined it on `Covered == 0`, twice, and the reader was told nothing was
// found while the loop held the material.
//
// Here the two empty searches are ADJACENT and the last two of five, so retrieval converges
// on them: the loop stops, which is right, and it stops by synthesising from what it holds,
// which is the whole difference.
func TestGate_AnAbsentWordAmongSearchesThatReturnedDocumentsDoesNotDecline(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AnAbsentWordAmongSearchesThatReturnedDocumentsDoesNotDecline")()
	client := &searchThenAnswer{searches: 5}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newMixedCorpus(t, 3, 5)

	res, err := l.Ask(context.Background(), Request{
		Question: "What does the librarian do with a search?", Root: c.root, Corpus: c,
	})

	require.NoError(t, err)
	assert.False(t, res.Trace.SearchExhausted,
		"three searches returned ten documents each; the loop held the material and told "+
			"the reader nothing was found")
	assert.Equal(t, "the answer is forty", res.Answer, "the model's own answer")
	assert.True(t, res.Trace.RetrievalConverged, "and it stopped, on the two empty searches")
	assert.Positive(t, res.Trace.DistinctDocs)
	require.Len(t, res.Trace.Coverage, 5)
	for i, cv := range res.Trace.Coverage {
		assert.Zero(t, cv.Covered, "search %d holds none of the query's terms", i)
	}
}

// Identify: this stand-in's project holds no documents.
func (c *wanderingCorpus) Identify(context.Context, string, Hints) ([]string, error) { return nil, nil }

// Identify forwards: the port requires it, and a wrapper cannot drop it.
func (c forgetfulWrapper) Identify(ctx context.Context, fragment string, hints Hints) ([]string, error) {
	return c.inner.Identify(ctx, fragment, hints)
}

// Identify: this stand-in's project holds no documents.
func (c *barrenCorpus) Identify(context.Context, string, Hints) ([]string, error) { return nil, nil }

// Identify: this stand-in's project holds no documents.
func (c *recoveringCorpus) Identify(context.Context, string, Hints) ([]string, error) {
	return nil, nil
}

// Identify: this stand-in's project holds no documents.
func (c *mixedCorpus) Identify(context.Context, string, Hints) ([]string, error) { return nil, nil }
