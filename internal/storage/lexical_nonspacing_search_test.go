package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// End-to-end: a query in a script without word delimiters must find the document that
// contains it, through the SHIPPED hybrid path rather than through the tokenizer alone
// (2026-08-08).
//
// The lexical half needs no backend, so these run in the ordinary gate: a planted corpus,
// a real search, and the BM25 scores the change exists to produce. The "before" is asserted
// with the previous tokenizer so the comparison is against a measured zero rather than an
// assumed one.

func nsProject(t *testing.T) (*FSGitStorage, string, string) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	return s, "ns", "proj"
}

func nsWrite(t *testing.T, s *FSGitStorage, ns, proj, path, body string) {
	t.Helper()
	_, err := s.Write(context.Background(), "sess", ns, proj, path, body, nil)
	require.NoError(t, err)
}

// nsScore returns the BM25 score the lexical half gives one path for one query, and
// whether the path was scored at all.
func nsScore(t *testing.T, s *FSGitStorage, ns, proj, query, path string) (float64, bool) {
	t.Helper()
	res, err := s.SearchFilesHybrid(context.Background(), ns, proj, query, "both", 20, "", "")
	require.NoError(t, err)
	for _, m := range res.Matches {
		if m.Path == path && m.Lexical != nil {
			return *m.Lexical, true
		}
	}
	return 0, false
}

// TestNonSpacingSearch_JapaneseFindsItsDocument is §3.1: the query returns the document
// containing the text and not the unrelated ones, and the same query found nothing before.
func TestNonSpacingSearch_JapaneseFindsItsDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacingSearch_JapaneseFindsItsDocument")()
	s, ns, proj := nsProject(t)
	// Text of the shape this corpus actually contains.
	nsWrite(t, s, ns, proj, "ja.md", "# 設計概要\n\nタグによるフィルタ・検索が可能である。\n")
	nsWrite(t, s, ns, proj, "other-ja.md", "# 別の文書\n\n注文の階層は三段までとする。\n")
	nsWrite(t, s, ns, proj, "en.md", "# Design overview\n\nFiltering and search by tag is possible.\n")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	const query = "フィルタ・検索"

	// BEFORE, measured rather than assumed: the whole run is one token, and no document
	// contains that token, so the query scores nothing anywhere.
	qBefore := preTokenize(query)
	scored := 0
	for _, path := range []string{"ja.md", "other-ja.md", "en.md"} {
		var body string
		switch path {
		case "ja.md":
			body = "# 設計概要\n\nタグによるフィルタ・検索が可能である。\n"
		case "other-ja.md":
			body = "# 別の文書\n\n注文の階層は三段までとする。\n"
		default:
			body = "# Design overview\n\nFiltering and search by tag is possible.\n"
		}
		docBefore := map[string]bool{}
		for _, tok := range preTokenize(body) {
			docBefore[tok] = true
		}
		for _, q := range qBefore {
			if docBefore[q] {
				scored++
			}
		}
	}
	assert.Zero(t, scored, "BEFORE: no document shares a term with the query")

	// AFTER, through the shipped search path.
	got, ok := nsScore(t, s, ns, proj, query, "ja.md")
	require.True(t, ok, "the document containing the text must be lexically scored")
	assert.Greater(t, got, 0.0, "and score above zero")
	t.Logf("query %q -> ja.md BM25 = %.4f", query, got)

	other, otherScored := nsScore(t, s, ns, proj, query, "other-ja.md")
	if otherScored {
		assert.Less(t, other, got, "an unrelated Japanese document must not outrank it")
		t.Logf("  other-ja.md = %.4f (shares only common characters)", other)
	}
	_, enScored := nsScore(t, s, ns, proj, query, "en.md")
	assert.False(t, enScored, "the English document shares no term with a Japanese query")
}

// TestNonSpacingSearch_PlantedThai is §3.2 and the test that matters most: it is what
// distinguishes a property-based rule from a CJK-shaped one.
func TestNonSpacingSearch_PlantedThai(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacingSearch_PlantedThai")()
	s, ns, proj := nsProject(t)
	nsWrite(t, s, ns, proj, "th.md", "# ระบบเอกสาร\n\nระบบค้นหาเอกสารของโครงการนี้ทำงานได้ดี\n")
	nsWrite(t, s, ns, proj, "th-other.md", "# บันทึก\n\nการประชุมประจำสัปดาห์ถูกเลื่อนออกไป\n")
	nsWrite(t, s, ns, proj, "en.md", "# Notes\n\nThe weekly meeting was postponed.\n")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	const query = "ค้นหาเอกสาร" // "document search"
	require.Empty(t, intersect(preTokenize(query), preTokenize("ระบบค้นหาเอกสารของโครงการนี้ทำงานได้ดี")),
		"BEFORE: the query and the document share no token")

	got, ok := nsScore(t, s, ns, proj, query, "th.md")
	require.True(t, ok, "Thai must be searchable — this is the property, not one language")
	assert.Greater(t, got, 0.0)
	t.Logf("query %q -> th.md BM25 = %.4f", query, got)

	other, otherScored := nsScore(t, s, ns, proj, query, "th-other.md")
	if otherScored {
		assert.Less(t, other, got, "the unrelated Thai document must not outrank it")
	}
}

// TestNonSpacingSearch_MixedDocument is §3.3: a query in one script finds a document whose
// text in that script sits beside English, and an English query on the same document is
// unaffected.
func TestNonSpacingSearch_MixedDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacingSearch_MixedDocument")()
	s, ns, proj := nsProject(t)
	nsWrite(t, s, ns, proj, "mixed.md",
		"# Handler design\n\nThe Handler agent is launched per Order. 実装はRohrpostが担当する。\n")
	nsWrite(t, s, ns, proj, "plain.md", "# Other\n\nThe Order pipeline is unrelated to this.\n")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	ja, ok := nsScore(t, s, ns, proj, "実装", "mixed.md")
	require.True(t, ok, "the Japanese run inside a mostly-English document is indexed")
	assert.Greater(t, ja, 0.0)

	en, ok := nsScore(t, s, ns, proj, "Handler agent", "mixed.md")
	require.True(t, ok, "and the English half still scores")
	assert.Greater(t, en, 0.0)
	t.Logf("mixed.md: 実装 = %.4f, \"Handler agent\" = %.4f", ja, en)
}

func intersect(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range b {
		set[x] = true
	}
	var out []string
	for _, x := range a {
		if set[x] {
			out = append(out, x)
		}
	}
	return out
}

// TestNonSpacingSearch_ExactModeUnchanged is §3.6: mode:"exact" is substring matching and
// must be byte-identical, since it never consulted the tokenizer.
func TestNonSpacingSearch_ExactModeUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacingSearch_ExactModeUnchanged")()
	s, ns, proj := nsProject(t)
	nsWrite(t, s, ns, proj, "ja.md", "# 設計概要\n\nタグによるフィルタ・検索が可能である。\n")
	nsWrite(t, s, ns, proj, "en.md", "# Design\n\nHandler agent per Order.\n")
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL drain")

	// The hit is the document holding the substring, at the line it is on (the third, counted
	// from 0); a string no document holds has none.
	for q, want := range map[string][]string{
		"フィルタ":                    {"ja.md@2"},
		"Handler":                 {"en.md@2"},
		"Handler agent per Order": {"en.md@2"},
		"nothing here":            nil,
	} {
		// SearchFiles IS mode:"exact" — the substring path.
		hits, err := exactSearch(s, ns, proj, textQuery(t, q), "both")
		require.NoError(t, err)
		var got []string
		for _, h := range hits {
			got = append(got, fmt.Sprintf("%s@%d", h.Path, h.Offset))
		}
		assert.Equal(t, want, got, "exact %q", q)
	}
}
