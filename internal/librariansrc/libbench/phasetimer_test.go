package libbench

// The timing breakdown has to ADD UP, and it has to not change what it measures
// (2026-08-12 directive "extreme duplication" §1, §4).
//
// Two failure modes are worth more than the numbers themselves:
//
//   - a timer that DOUBLE-COUNTS, so the parts exceed the whole and a phase looks larger
//     than it is. That shows up as a negative remainder, and it is asserted against here.
//   - a wrapper that DROPS a capability the librarian type-asserts — BudgetedCorpus, the
//     lexical-coverage pair — so the loop behaves differently while being timed. That would
//     make every number a measurement of a different pipeline.
//
// Hermetic: fake client and fake embedder, no inference, no network.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestPhases_PartsSumToTheWhole — attributed + remainder must equal the measured total, on
// every row, and the remainder must not be negative.
func TestPhases_PartsSumToTheWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPhases_PartsSumToTheWhole")()
	spec := runnerSpec(0x71E5)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, 1, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: &runnerEmbedder{dims: 8},
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
		PhaseTiming: true,
	})
	require.NoError(t, err)
	require.NotEmpty(t, rep.Rows)

	for _, row := range rep.Rows {
		if row.Excluded {
			continue
		}
		p := row.Phases
		assert.Equalf(t, p.TotalMS, p.AttributedM+p.RemainderMS,
			"%s: attributed + remainder must be the total", row.QuestionID)
		assert.GreaterOrEqualf(t, p.RemainderMS, int64(0),
			"%s: a negative remainder means a timer double-counted (llm=%d search=%d read=%d list=%d rerank=%d total=%d)",
			row.QuestionID, p.LLMWallMS, p.SearchWall, p.ReadWall, p.ListWall, p.RerankWall, p.TotalMS)

		// The step count is the actual number of round-trips, recorded rather than
		// inferred: §1 asks for the count, not for whether two runs agreed on it.
		assert.Positivef(t, p.LLMCalls, "%s: a question must make at least one round-trip", row.QuestionID)
		assert.Lenf(t, p.RoundTrips, p.LLMCalls, "%s: one record per round-trip", row.QuestionID)

		var sum int64
		for i, rt := range p.RoundTrips {
			assert.Equalf(t, i+1, rt.N, "%s: round trips are numbered in order", row.QuestionID)
			assert.Positivef(t, rt.PromptChars, "%s: round trip %d sent no prompt", row.QuestionID, rt.N)
			sum += rt.WallMS
		}
		assert.Equalf(t, p.LLMWallMS, sum, "%s: the per-round-trip walls must sum to the LLM total", row.QuestionID)
	}
}

// TestPhases_RecorderIsPerQuestion — a recorder that accumulated across questions would make
// every question after the first look progressively slower.
func TestPhases_RecorderIsPerQuestion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPhases_RecorderIsPerQuestion")()
	spec := runnerSpec(0x71E6)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, 1, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: &runnerEmbedder{dims: 8},
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
		PhaseTiming: true,
	})
	require.NoError(t, err)
	require.Greater(t, len(rep.Rows), 1)

	for _, row := range rep.Rows {
		if row.Excluded {
			continue
		}
		// Each question's own total bounds its own phases. If the recorder leaked between
		// questions, a later row's attributed time would exceed the wall it was measured in.
		assert.LessOrEqualf(t, row.Phases.AttributedM, row.WallMS+1,
			"%s: attributed time exceeds the question's own wall — the recorder leaked", row.QuestionID)
	}
}

// TestPhases_TimingIsOffByDefault — the wrappers must not exist for callers that did not ask
// for them, or every earlier recorded run would have been measuring a different pipeline.
func TestPhases_TimingIsOffByDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPhases_TimingIsOffByDefault")()
	spec := runnerSpec(0x71E7)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, 1, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: &runnerEmbedder{dims: 8},
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotEmpty(t, rep.Rows)
	for _, row := range rep.Rows {
		assert.Zerof(t, row.Phases.LLMCalls, "%s: no timing without PhaseTiming", row.QuestionID)
		assert.Zerof(t, row.Phases.TotalMS, "%s: no timing without PhaseTiming", row.QuestionID)
	}
}

// budgetProbe is a Corpus that records whether the capabilities the librarian type-asserts
// reached it. It exists to pin the wrapper's forwarding, which is the failure that would make
// the timings a measurement of a different pipeline. (SetReadBudget is no longer among the
// forwarded capabilities: the corpus stopped implementing BudgetedCorpus when the chunk
// filter — the cap's only consumer — was removed, so there is nothing to forward to.)
type budgetProbe struct {
	librarian.Corpus
	coverage    bool
	coverageTop bool
}

func (b *budgetProbe) CoverageOfLastSearch() librarian.SearchCoverage {
	b.coverage = true
	return librarian.SearchCoverage{Known: true}
}
func (b *budgetProbe) CoverageOfLastSearchTop(int) librarian.SearchCoverage {
	b.coverageTop = true
	return librarian.SearchCoverage{Known: true}
}

// TestPhases_WrapperForwardsEveryAssertedCapability — the lexical-coverage pair must pass
// through: dropping it leaves the loop with Known=false on every search and changes when it
// decides a search is exhausted.
func TestPhases_WrapperForwardsEveryAssertedCapability(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPhases_WrapperForwardsEveryAssertedCapability")()
	probe := &budgetProbe{}
	wrapped := &timedCorpus{inner: probe, rec: newPhaseRecorder()}

	// The wrapper must satisfy the interfaces at all, or the assertion in the librarian
	// fails before forwarding is even reached.
	var _ librarian.Corpus = wrapped

	lc, ok := librarian.Corpus(wrapped).(librarian.LexicalCoverage)
	require.True(t, ok, "the timed corpus must still report lexical coverage")
	assert.True(t, lc.CoverageOfLastSearch().Known)
	assert.True(t, probe.coverage, "CoverageOfLastSearch must reach the inner corpus")

	w, ok := librarian.Corpus(wrapped).(librarian.LexicalCoverageWindow)
	require.True(t, ok, "the timed corpus must still report windowed coverage")
	assert.True(t, w.CoverageOfLastSearchTop(3).Known)
	assert.True(t, probe.coverageTop, "CoverageOfLastSearchTop must reach the inner corpus")
}
