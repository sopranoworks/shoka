package storage

import (
	"testing"
	"time"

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
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")
	path, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	return s, path
}

func tcOf(t *testing.T, projectPath, query string) TermCoverage {
	t.Helper()
	st, err := buildLexicalStats(projectPath)
	require.NoError(t, err)
	require.NotZero(t, st.n)
	return st.termCoverage(query)
}

// TestTermCoverage_PartlyAbsentQuery is the defect the change exists for. "helm shoka"
// read 10/10 COVERED under the document-level statistic because every returned document
// contained "shoka"; the informative half of the query was invisible.
func TestTermCoverage_PartlyAbsentQuery(t *testing.T) {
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
	_, path := tcProject(t, map[string]string{"a.md": "The handler agent runs per order."})
	// handler_agent splits on the underscore exactly as the index did.
	cov := tcOf(t, path, "handler_agent")
	assert.ElementsMatch(t, []string{"handler", "agent"}, cov.Present)
	assert.Empty(t, cov.Absent)
}
