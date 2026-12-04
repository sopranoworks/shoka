package search

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// errFixtureJudge is a judge that will not answer. What it IS does not matter — every
// refusal takes the same path — so the fixture states one rather than borrowing a
// package's sentinel.
var errFixtureJudge = errors.New("the fixture's judge refuses")

// TestTheJudgeIsNotAskedTwiceForOneQuestion is §2a's pin, and it is pinned FROM INSIDE
// because there is nothing outside to pin it with: the cache has no accessor, no
// configuration, no statistic and no invalidation, so a consumer cannot tell whether the
// order it was handed came from a call or from a hit. What a consumer CAN tell is that
// the order is the same either way, which is the correctness half and is asserted here
// too.
//
// The question is the field's, so asking it twice is asking one field twice — which is
// exactly the case pkg/librarian's reranker cached for (the composing loop, since removed, re-issuing a query) and
// exactly the case that stopped being cached when the stage moved inside the path.
//
// BREAK AND RESTORE (2026-08-22 §2a): with the lookup removed from C.rerank — the judge
// asked unconditionally, which is what shipped at d3e2213 — the second ask reaches it:
//
//	--- FAIL: TestTheJudgeIsNotAskedTwiceForOneQuestion/the_same_question_twice
//	    Error: Not equal: expected: 1 actual: 2
//	    Messages: the judge said what it had to say the first time
func TestTheJudgeIsNotAskedTwiceForOneQuestion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgeIsNotAskedTwiceForOneQuestion")()
	build := func() (*testCorpus, *int) {
		asked := 0
		corpus := &testCorpus{name: "verdict-pin", vec: mustVec(unit(1, 0, 0, 0, 0, 0, 0, 0))}
		for i := 0; i < 6; i++ {
			corpus.meanings = append(corpus.meanings,
				chunkWithVec(fmt.Sprintf("d%d.md", i), 0, unit(1, float64(i+1)/4, 0, 0, 0, 0, 0, 0)))
		}
		// A judge that reverses what it is shown, so the order it produces cannot be
		// reproduced by accident and a second call would be visible in the result if
		// the verdict were not the same one.
		corpus.judge = judgePin(func(_ context.Context, _ string, cs []Candidate) ([]Score, error) {
			asked++
			out := make([]Score, len(cs))
			for i := range out {
				out[i] = Score{At: i, Value: float64(i)}
			}
			return out, nil
		})
		return corpus, &asked
	}

	t.Run("the same question twice", func(t *testing.T) {
		corpus, asked := build()
		q := askOf(t, corpus, "a question", 0)

		first, _, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		second, outcome, err := q.ToCvec(context.Background())
		require.NoError(t, err)

		require.Equal(t, 1, *asked, "the judge said what it had to say the first time")
		require.Equal(t, first.Keys(), second.Keys(),
			"and a hit is the same verdict: the second ranking is the first one")
		require.Equal(t, 0, outcome.Calls,
			"a hit is not an attempt — the outcome counts asks of the judge, and this did not ask")
		require.Equal(t, 0, outcome.Degraded)
	})

	t.Run("the same words over a different set", func(t *testing.T) {
		corpus, asked := build()
		q := askOf(t, corpus, "a question", 0)

		_, _, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		// One more document, indexed between the two asks. The question's words have
		// not changed and the field has not changed; the passages the judge would be
		// shown have, so the verdict it gave is not a verdict about this.
		corpus.meanings = append(corpus.meanings,
			chunkWithVec("late.md", 0, unit(1, 0.05, 0, 0, 0, 0, 0, 0)))

		ranked, outcome, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		require.Equal(t, 2, *asked,
			"a verdict is over a SET; a different set is a different question to put")
		require.Equal(t, 1, outcome.Calls)
		require.Contains(t, ranked.Keys(), "late.md")
	})

	// The key covers the VECTOR as well as the words, and this is the case that says
	// so: one document re-embedded between two asks, with its text untouched. Under the
	// old key — the phrase and the passages — the second ask would be answered with a
	// verdict taken before the re-embedding, which is a score attributed to a
	// measurement that no longer exists. The judge here reads what it is shown, so its
	// verdict differs when the vectors do.
	t.Run("the same words over a re-embedded document", func(t *testing.T) {
		corpus, asked := build()
		q := askOf(t, corpus, "a question", 0)

		_, _, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, *asked)

		// Same path, same words, a new vector: the sweep re-embedded d3.md.
		for i, m := range corpus.meanings {
			if m.Key() == "d3.md" {
				corpus.meanings[i] = chunkWithVec("d3.md", 0, unit(1, 0.99, 0, 0, 0, 0, 0, 0))
			}
		}

		_, outcome, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		require.Equal(t, 2, *asked,
			"a verdict is a function of everything the judge is shown, and it is shown the vector")
		require.Equal(t, 1, outcome.Calls)
	})

	t.Run("a refusal is not remembered as one", func(t *testing.T) {
		corpus, _ := build()
		asked, refuse := 0, true
		corpus.judge = judgePin(func(_ context.Context, _ string, cs []Candidate) ([]Score, error) {
			asked++
			if refuse {
				return nil, errFixtureJudge
			}
			out := make([]Score, len(cs))
			for i := range out {
				out[i] = Score{At: i, Value: float64(i)}
			}
			return out, nil
		})
		q := askOf(t, corpus, "a question", 0)

		kept, outcome, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, outcome.Degraded, "the first ask degraded and the fused order stood")

		refuse = false
		judged, outcome, err := q.ToCvec(context.Background())
		require.NoError(t, err)
		require.Equal(t, 2, asked,
			"an unreachable moment is not a field-long outage: the judge is asked again")
		require.Equal(t, 1, outcome.Calls)
		require.NotEqual(t, kept.Keys(), judged.Keys(), "and this time its verdict is the order")
	})
}
