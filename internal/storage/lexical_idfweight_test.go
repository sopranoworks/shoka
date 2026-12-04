package storage

// idf as a WEIGHT, not as a ranking (2026-08-09).
//
// a2621a0 killed the idf-RANKED coverage rule on an arithmetic identity: absent terms all
// share the maximum idf, so "is the most informative term present" collapses to "are all
// terms present". That closed the rule but not the statistic — what had never been measured
// was idf as a WEIGHT: a coverage fraction in which a rare absent term counts for more than
// a common one.
//
// This closes that too, and by a second identity rather than by a measurement, because the
// question turns out to be decidable from the formula:
//
//	idf(t) = log(1 + (N - n + 0.5)/(n + 0.5))
//
// The argument of the log exceeds 1 for every n in [0, N] — the numerator is at its smallest
// when n = N, where it is 0.5, and the denominator is finite — so idf is STRICTLY POSITIVE
// for every term, including one that occurs in every document of the corpus.
//
// The consequence is what matters. The only DECISION the coverage fraction drives is
// SearchCoverage.Uncovered(), which fires when NO query term is present. Weighting a sum by
// strictly positive weights cannot move it away from zero and cannot move it to zero:
//
//	sum(idf(t) for present t) == 0   <=>   there are no present terms   <=>   Covered == 0
//
// So an idf-weighted coverage fraction refuses exactly the searches the unweighted count
// refuses, on every corpus, whatever its df distribution. The weighted fraction differs
// NUMERICALLY on searches where some terms are present and some are not, but that number is
// reported in the trace and nothing acts on it.
//
// This is the same class of finding as a2621a0 and is recorded the same way — as a test that
// names the rejected variant and asserts the shape it fails on — so it cannot rot silently.

import (
	"math"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// idfIsStrictlyPositive is the premise. It is swept over the whole domain rather than
// spot-checked, because the claim is about every term a corpus can contain.
func TestIDFWeight_IsStrictlyPositiveForEveryDocumentFrequency(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIDFWeight_IsStrictlyPositiveForEveryDocumentFrequency")()
	for _, n := range []int{1, 2, 3, 10, 100, 1000, 10000} {
		st := &lexicalStats{n: n, dfs: map[string]int{}}
		for df := 0; df <= n; df++ {
			st.dfs["t"] = df
			got := st.idf("t")
			require.Greater(t, got, 0.0,
				"idf must be > 0 for df=%d of N=%d; a zero weight would let a PRESENT term "+
					"contribute nothing and break the equivalence this file rests on", df, n)
			require.False(t, math.IsNaN(got) || math.IsInf(got, 0), "df=%d N=%d", df, n)
		}
	}
}

// THE FINDING: an idf-weighted coverage fraction is zero exactly when the unweighted count
// is zero, so it refuses exactly the same searches. The rejected variant is evaluated here
// beside the shipped rule, on the shapes that would separate them if anything could.
func TestIDFWeight_ChangesNoRefusalTheUnweightedCountWouldNotMake(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIDFWeight_ChangesNoRefusalTheUnweightedCountWouldNotMake")()
	const n = 500
	st := &lexicalStats{n: n, dfs: map[string]int{
		"ubiquitous": n,   // in EVERY document: the lowest possible weight, still > 0
		"common":     250, // half
		"rare":       1,   // the highest weight a present term can carry
		"absent":     0,   // occurs nowhere
		"absent2":    0,
	}}

	// weighted is the rejected variant: the share of the query's INFORMATION the corpus
	// holds, rather than the share of its terms.
	weighted := func(terms []string) float64 {
		var num, den float64
		for _, t := range terms {
			w := st.idf(t)
			den += w
			if st.dfs[t] > 0 {
				num += w
			}
		}
		if den == 0 {
			return 0
		}
		return num / den
	}
	// unweighted is the shipped statistic: Covered/Total.
	unweighted := func(terms []string) float64 {
		present, total := 0, 0
		for _, t := range terms {
			total++
			if st.dfs[t] > 0 {
				present++
			}
		}
		if total == 0 {
			return 0
		}
		return float64(present) / float64(total)
	}

	cases := map[string][]string{
		"nothing present":              {"absent", "absent2"},
		"only the ubiquitous term":     {"ubiquitous", "absent", "absent2"},
		"only the rare term":           {"rare", "absent", "absent2"},
		"everything present":           {"ubiquitous", "common", "rare"},
		"mixed":                        {"rare", "common", "absent"},
		"one ubiquitous term alone":    {"ubiquitous"},
		"one absent term alone":        {"absent"},
		"ubiquitous plus rare, absent": {"ubiquitous", "rare", "absent", "absent2"},
	}

	for name, terms := range cases {
		t.Run(name, func(t *testing.T) {
			w, u := weighted(terms), unweighted(terms)
			// The refusal is "is this zero", and the two agree on it in every shape.
			assert.Equal(t, u == 0, w == 0,
				"weighted=%.6f unweighted=%.6f — the two must agree about ZERO, which is the "+
					"only thing Uncovered() asks", w, u)
		})
	}

	// And the case that would have been the whole point if idf could be zero: a query whose
	// ONLY present term is in every document still counts as covered under both.
	assert.Greater(t, weighted([]string{"ubiquitous", "absent"}), 0.0,
		"a present term in every document still carries weight, so this is not a refusal")
	assert.Greater(t, unweighted([]string{"ubiquitous", "absent"}), 0.0)

	// The variant is not IDENTICAL — it differs numerically, which is why it looked
	// promising. It simply differs nowhere a decision is taken.
	assert.NotEqual(t, weighted([]string{"rare", "absent"}), unweighted([]string{"rare", "absent"}),
		"the weighted fraction does differ as a NUMBER; it is reported, and nothing acts on it")
}
