package storage

import (
	"math"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Per-term coverage against a real project (2026-08-08).
//
// The statistic is now "which of the query's terms exist in this corpus at all". These pin
// the two properties that decide whether it is safe to act on: it must not read a query as
// foreign when only part of it is, and it must not read a script it cannot split as wholly
// absent.

func tcProject(t *testing.T, docs map[string]string) (*FSGitStorage, string) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for p, body := range docs {
		nsWrite(t, s, "ns", "proj", p, body)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")
	path, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	return s, path
}

func tcOf(t *testing.T, projectPath, query string) TermCoverage {
	t.Helper()
	st, err := buildLexicalStats(projectPath, unlandedOrders)
	require.NoError(t, err)
	require.NotZero(t, docCount(st))
	return coverageOf(st, lexicalTokens(query))
}

// TestTermCoverage_PartlyAbsentQuery is the defect the change exists for. "helm shoka"
// read 10/10 COVERED under the document-level statistic because every returned document
// contained "shoka"; the informative half of the query was invisible.
func TestTermCoverage_PartlyAbsentQuery(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTermCoverage_PartlyAbsentQuery")()
	_, path := tcProject(t, map[string]string{
		"a.md": "Shoka stores documents and serves them over MCP.",
		"b.md": "Shoka has a web UI.",
	})

	cov := tcOf(t, path, "helm shoka")
	assert.True(t, cov.Known)
	assert.Equal(t, []string{"shoka"}, cov.Present)
	assert.Equal(t, []string{"helm"}, cov.Absent, "the informative half is now visible")

	all := tcOf(t, path, "kubernetes helm")
	assert.Empty(t, all.Present, "a query none of whose words the corpus uses")
	assert.Len(t, all.Absent, 2)
}

// TestTermCoverage_DuplicatesCollapse: "shoka shoka" asks about one term.
func TestTermCoverage_DuplicatesCollapse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTermCoverage_DuplicatesCollapse")()
	_, path := tcProject(t, map[string]string{"a.md": "Shoka stores documents."})
	cov := tcOf(t, path, "shoka shoka helm helm")
	assert.Equal(t, []string{"shoka"}, cov.Present)
	assert.Equal(t, []string{"helm"}, cov.Absent)
}

// TestTermCoverage_ANonSpacingQueryIsNotWhollyAbsent is the hazard e335c15 removed the
// blocker for: before the tokenizer split scripts without word spacing, a Japanese query
// was ONE token present in no term table, so a per-term rule would have read every such
// query as wholly absent and refused it on sight.
func TestTermCoverage_ANonSpacingQueryIsNotWhollyAbsent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTermCoverage_ANonSpacingQueryIsNotWhollyAbsent")()
	_, path := tcProject(t, map[string]string{
		"ja.md": "# 設計概要\n\nタグによるフィルタ・検索が可能である。\n",
		"th.md": "# ระบบเอกสาร\n\nระบบค้นหาเอกสารของโครงการนี้ทำงานได้ดี\n",
	})

	for _, tc := range []struct{ name, query string }{
		{"Japanese", "検索"},
		{"Thai", "ค้นหาเอกสาร"},
	} {
		cov := tcOf(t, path, tc.query)
		assert.NotEmpty(t, cov.Present, "%s: the query's terms must be findable", tc.name)
		assert.Empty(t, cov.Absent,
			"%s: a query in the corpus's own script must not read as absent", tc.name)
	}

	// And a non-spacing query the corpus genuinely does not use is still detectable.
	cov := tcOf(t, path, "量子力学")
	assert.Empty(t, cov.Present, "an absent Japanese query is still absent")
	assert.NotEmpty(t, cov.Absent)
}

// TestTermCoverage_UsesTheSharedTokenizer: a per-term rule that split the query its own way
// would reintroduce the indexing/query divergence the codebase keeps one function to avoid.
func TestTermCoverage_UsesTheSharedTokenizer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTermCoverage_UsesTheSharedTokenizer")()
	_, path := tcProject(t, map[string]string{"a.md": "The handler agent runs per order."})
	// handler_agent splits on the underscore exactly as the index did.
	cov := tcOf(t, path, "handler_agent")
	assert.ElementsMatch(t, []string{"handler", "agent"}, cov.Present)
	assert.Empty(t, cov.Absent)
}

// TestPreSplitTermsComputeIdenticalCoverageAndScores pins the string-half migration's
// central identity BY VALUE: handing termCoverage and lexicalRank the one pre-split
// qterms slice computes exactly what splitting the raw string at each consumer
// computed — same Present/Absent coverage, same BM25 scores to the bit, same order.
// The queries include a duplicate term, mixed case, and punctuation, because those
// are where a second split could have quietly disagreed with the first.
func TestPreSplitTermsComputeIdenticalCoverageAndScores(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPreSplitTermsComputeIdenticalCoverageAndScores")()
	_, path := tcProject(t, map[string]string{
		"a.md": "The beacon and the lighthouse share a harbour signal.",
		"b.md": "A harbour without a beacon is a harbour in the dark.",
		"c.md": "Nothing here matches the query's rarer words.",
	})
	st, err := buildLexicalStats(path, unlandedOrders)
	require.NoError(t, err)
	require.NotZero(t, st.n)

	for _, query := range []string{
		"beacon harbour",
		"harbour harbour beacon",
		"Beacon LIGHTHOUSE, signal!",
		"absentterm beacon",
	} {
		qterms := lexicalTokens(query)

		// Coverage: the shared slice against a fresh split of the same text.
		require.Equal(t, coverageOf(st, lexicalTokens(query)), coverageOf(st, qterms),
			"coverage diverged for %q: pre-split terms are not what a fresh split computes", query)

		// Scores: per document, to the bit, and the ranked output whole.
		for p := range st.tf {
			fresh := scoreOf(st, lexicalTokens(query), p)
			shared := scoreOf(st, qterms, p)
			require.Equal(t, math.Float64bits(fresh), math.Float64bits(shared),
				"%q on %s: BM25 score diverged between fresh-split and pre-split terms", query, p)
		}
		require.Equal(t, streamOf(st, lexicalTokens(query)), streamOf(st, qterms),
			"the retrieval diverged for %q", query)
	}
}
