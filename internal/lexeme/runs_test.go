package lexeme

import (
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A space is a boundary; a change of script is not (2026-09-09).
//
// A run is a maximal stretch of the text with no separator in it. What ends a run is
// unchanged — the separator rule is lexicalScan's own and this work does not touch it —
// and what no longer ends one is a change of script.

// preRuns is the run SPLIT as it stood BEFORE this change: a run ended wherever
// nonSpacingScript changed. It takes text with no separators in it, which is all it and
// preSplit below are used on.
//
// They are here so that every claim about what did and did not change is COMPUTED from the
// old rule rather than typed from memory.
func preRuns(text string) []string {
	rs := []rune(strings.Map(unicode.ToLower, text))
	var out []string
	for i := 0; i < len(rs); {
		ns := unicode.Is(nonSpacingScript, rs[i])
		j := i
		for j < len(rs) && unicode.Is(nonSpacingScript, rs[j]) == ns {
			j++
		}
		out = append(out, string(rs[i:j]))
		i = j
	}
	return out
}

// preSplit is preRuns plus the treatment a run got when no analyser answered for it: a
// non-delimiting run became overlapping bigrams and a space-delimited run became one token.
//
// It models the UNCLAIMED path only. A run with kana in it went to kagome then as it does
// now, and preSplit says nothing about what kagome did with it.
func preSplit(text string) []string {
	var out []string
	for _, part := range preRuns(text) {
		rs := []rune(part)
		if len(rs) < 2 || !unicode.Is(nonSpacingScript, rs[0]) {
			out = append(out, part)
			continue
		}
		for k := 0; k+1 < len(rs); k++ {
			out = append(out, string(rs[k:k+2]))
		}
	}
	return out
}

// TestASeparatorEndsARunAndAChangeOfScriptDoesNot is the rule itself, asserted on one pair
// of characters so that nothing else can be what makes the difference.
//
// The same two characters, four times: with nothing between them they are one run, and with
// any separator between them they are two. Under the previous rule the first row split as
// well, because 案 and A are written in scripts that treat their word boundaries
// differently — a boundary nobody wrote.
func TestASeparatorEndsARunAndAChangeOfScriptDoesNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASeparatorEndsARunAndAChangeOfScriptDoesNot")()
	// RE-PINNED 2026-09-09 (any non-delimiting character claims the run). The first
	// assertion said []string{"案a"} — one bigram across the join, because a run with no
	// kana was claimed by nothing. The run is claimed now and IPADIC divides it, so the
	// TERMS of "案A" and of "案 A" agree again. The rule is still the rule; what shows it
	// is no longer this pair, so the pair below shows it instead.
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案A")),
		"no separator: one run, and the analyser divides it")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案 A")), "a space ends a run")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案,A")), "so does punctuation")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案_A")),
		"and so does the underscore, which is a separator and is not changed here")

	// Where the boundary still shows, in two ways that are not about which characters
	// come out.
	//
	// RE-PINNED 2026-09-09 (a neighbourhood holding an unknown is one unknown stretch).
	// This pair was "ระบบ2" → {"ระ","ะบ","บบ","บ2"} against "ระบบ 2" →
	// {"ระ","ะบ","บบ","2"}: the digit inside the stretch with no separator and outside it
	// with one. A digit carries no non-delimiting character, so it now bounds the
	// neighbourhood either way and the two agree. The pair below shows the boundary on
	// characters that are all non-delimiting, where a separator is the only thing that
	// can divide them.
	assert.Equal(t, []string{"文档", "档检", "检索", "索系", "系统"},
		texts(tokensOf(t, "文档检索系统")),
		"no separator: one run, one neighbourhood, the bigrams of the whole compound")
	assert.Equal(t, []string{"文档", "检索", "索系", "系统"},
		texts(tokensOf(t, "文档 检索系统")),
		"a separator: two runs, two neighbourhoods, and no bigram crosses it")

	// And the ANALYSIS differs, which is what the run being the context means. Handed
	// "で設定する" alone IPADIC reads で as 接続詞 and keeps it; handed the whole run it
	// reads the same character as the particle it is and drops it.
	assert.False(t, ordinaries(tokensOf(t, "MCP で設定する"))["で"],
		"a separator ends the context, and で at the head of one is read as a conjunction")
	assert.True(t, ordinaries(tokensOf(t, "MCPで設定する"))["で"],
		"inside the run it is the particle it is")

	// The old rule, computed: it gave the same answer with and without the separator,
	// which is the thing that stopped being true when the run split changed.
	assert.Equal(t, []string{"案", "a"}, preSplit("案A"),
		"what the split used to be: the change of script ended the run")
}

// TestTheSeparatorSetIsUnchanged pins what a separator IS, because this work moved the
// boundary rule and the temptation is to move this with it.
//
// It is lexicalScan's own rule and it is untouched: a letter or a digit or a character of a
// script without word delimiters continues a run, and everything else ends one. The
// underscore is on the ending side deliberately — splitting "handler_agent" into its two
// words is a measured decision recorded in splitScan's own comment — and this change does
// not revisit it.
func TestTheSeparatorSetIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSeparatorSetIsUnchanged")()
	for _, sep := range []string{" ", "\t", "\n", "_", "-", ".", ",", "=", "/", `"`, "(", ":"} {
		assert.Equalf(t, []string{"ab", "cd"}, texts(tokensOf(t, "ab"+sep+"cd")),
			"%q ends a run", sep)
	}
	for _, join := range []string{"1", "9"} {
		assert.Equalf(t, []string{"ab" + join + "cd"}, texts(tokensOf(t, "ab"+join+"cd")),
			"a digit does not end a run")
	}
	assert.Equal(t, []string{"handler", "agent"}, texts(tokensOf(t, "handler_agent")),
		"the identifier is still the words it is made of")
}

// TestTheWholeRunIsWhatTheAnalyserSees is the claim rule against the wider runs, and it is
// the case the run split changed for.
//
// # What it used to assert, and why the name moved
//
// It was TestOneKanaClaimsTheWholeRun, and its subject was that ONE kana anywhere in a run
// was enough to hand the whole run to the analyser. That test is gone as a test because the
// claim rule no longer asks about kana at all (2026-09-09, any non-delimiting character
// claims the run) — every assertion it made is below, and two of them are re-pinned in
// place with what they used to say.
func TestTheWholeRunIsWhatTheAnalyserSees(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWholeRunIsWhatTheAnalyserSees")()
	// The case the run split exists for. "an" is a content term because IPADIC placed it
	// 名詞; under the split before it, it was a two-letter run of its own and the surface
	// list dropped it.
	got := tokensOf(t, "項目ANを実装")
	assert.Equal(t, []string{"項目", "an", "を", "実装"}, texts(got))
	assert.False(t, ordinaries(got)["an"],
		"the label is a term the reader can search for, which is what this is for")
	assert.Equal(t, []string{"項目", "an", "を実装"}, preRuns("項目ANを実装"),
		"what it used to be: three runs, and 'an' was one of them")
	assert.True(t, ordinarySurface("an"),
		"and a two-letter Latin run of its own is what the surface list is asked about, "+
			"which is where the label was lost")

	// Both letters, and 方式 as one word rather than one bigram pair and one word.
	got = tokensOf(t, "方式Aと方式B")
	assert.Equal(t, []string{"方式", "a", "と", "方式", "b"}, texts(got))
	assert.False(t, ordinaries(got)["a"])
	assert.False(t, ordinaries(got)["b"])

	// RE-PINNED 2026-09-09 (any non-delimiting character claims the run). This said
	//	assert.Equal(t, []string{"案a"}, texts(tokensOf(t, "案A")))
	// with the message that one kana anywhere was enough and 案A had none. The claim test
	// is the script property now, so both are claimed and both are divided.
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案A")),
		"no kana at all, and it is claimed on the script property")
	assert.Equal(t, []string{"案", "a", "の", "実装"}, texts(tokensOf(t, "案Aの実装")),
		"and every part of the run is placed, the Latin included")

	// RE-PINNED 2026-09-09. This said
	//	assert.Equal(t, []string{"保持", "持期", "期間"}, texts(tokensOf(t, "保持期間")))
	// under the comment "a run of Han with no kana is still not claimed". That is the
	// sentence this directive deletes: Han is claimed, and the undecidable case is
	// answered by the dictionary's verdict rather than by refusing the run.
	assert.Equal(t, []string{"保持", "期間"}, texts(tokensOf(t, "保持期間")),
		"a run of Han is claimed, and IPADIC places both compounds")
}

// TestAPureUndictionariedScriptIsByteIdentical is the §2 requirement, computed against the
// old rule rather than against a hand-written expectation.
//
// A run written wholly in a script no analyser answers for was one run before and is one run
// now, so its bigrams cannot have moved. This is the half of the requirement that holds
// unconditionally.
func TestAPureUndictionariedScriptIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPureUndictionariedScriptIsByteIdentical")()
	for _, text := range []string{
		"ระบบค้นหาเอกสารของโครงการ",
		"ກອງປະຊຸມແລະບົດລາຍງານ",
		"ឯកសារនិងរបាយការណ៍",
		"စာရွက်စာတမ်းများနှင့်အစီရင်ခံစာ",
		// RE-PINNED 2026-09-09 (any non-delimiting character claims the run):
		// "保持期間運用記録" was in this list and is not undictionaried. IPADIC
		// holds all four compounds, so it is now placed as four words rather than
		// bigrammed, and asserting it here would be asserting that the analyser
		// does not run. What the Han case does instead is measured and pinned in
		// claims_test.go.
		"ก",
	} {
		assert.Equalf(t, preSplit(text), texts(tokensOf(t, text)),
			"%q: a run nothing claims is what it always was, byte for byte", text)
	}

	// And a phrase with a separator in it, so the claim covers more than one run.
	const phrase = "ระบบ ค้นหาเอกสาร"
	var want []string
	for _, part := range strings.Split(phrase, " ") {
		want = append(want, preSplit(part)...)
	}
	assert.Equal(t, want, texts(tokensOf(t, phrase)))
}

// TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch is the OTHER half of §2, re-pinned.
//
// # What it used to assert
//
// It was TestAMixedRunNoAnalyserAnswersForBigramsAcrossTheJoin, and it asserted that a run
// carrying a non-delimiting character and no kana was bigrams over the WHOLE run, so the
// bigrams crossed the script join: "MCP設定" was mc, cp, p設, 設定 and held no term "mcp",
// and it closed with require.False(t, doc["mcp"]) — the cost, stated where it would be
// violated.
//
// That cost is gone, and this is where it is recorded as gone. Every one of those runs is
// claimed now, IPADIC divides it, and the join is crossed ONLY inside a maximal stretch it
// returned UNKNOWN. The final assertion is the same assertion with the opposite verdict.
func TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch")()
	for _, tc := range []struct {
		text   string
		split  []string // the run split before 2026-09-09, computed
		joined []string // one run, unclaimed — what this replaces, computed
		now    []string
	}{
		{"MCP設定", []string{"mcp", "設定"}, []string{"mc", "cp", "p設", "設定"}, []string{"mcp", "設定"}},
		{"案A", []string{"案", "a"}, []string{"案a"}, []string{"案", "a"}},
		{"a実b", []string{"a", "実", "b"}, []string{"a実", "実b"}, []string{"a", "実", "b"}},
		// RE-PINNED 2026-09-09 (a neighbourhood holding an unknown is one unknown
		// stretch). The last column was {"ระ","ะบ","บบ","บ2"} and this row was
		// described as the one place the join is still crossed, because IPADIC
		// returned both the Thai and the digit UNKNOWN and the join was over
		// consecutive unknowns. The join is over the non-delimiting neighbourhood
		// now, and the digit is not in it — so nothing crosses the join here
		// either, and the run split's own column is what it gives.
		{"ระบบ2", []string{"ระ", "ะบ", "บบ", "2"}, []string{"ระ", "ะบ", "บบ", "บ2"}, []string{"ระ", "ะบ", "บบ", "2"}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.split, preSplit(tc.text), "what the run split gave")
			assert.Equal(t, tc.joined, texts(oldUnclaimed(tc.text)),
				"what one unclaimed run gave, which is what this replaces")
			assert.Equal(t, tc.now, texts(tokensOf(t, tc.text)), "what this rule gives")
		})
	}

	// The retrieval consequence, in the place its opposite used to be asserted: the
	// question and the document are tokenised by the same function, and "MCP" alone is
	// now one of the document's terms.
	doc := map[string]bool{}
	for _, tk := range texts(tokensOf(t, "この MCP設定 を読む")) {
		doc[tk] = true
	}
	for _, tk := range texts(tokensOf(t, "MCP設定")) {
		assert.Truef(t, doc[tk], "%q: the question's term is a term of the document", tk)
	}
	require.True(t, doc["mcp"],
		"and 'MCP' alone is one of them, which is what this buys; "+
			"it asserted require.False here until 2026-09-09")
}

// TestASpaceDelimitedTextIsUnchangedTermForTerm is the other side of the requirement: the
// rule moved a boundary that only ever fell inside a run with no separator in it, so text
// that separates its words cannot have moved at all.
func TestASpaceDelimitedTextIsUnchangedTermForTerm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASpaceDelimitedTextIsUnchangedTermForTerm")()
	for _, text := range []string{
		"what is the retention policy for the audit trail",
		"der Aufbau des Systems und die Rohrpost",
		"handler_agent MaxDepth=3 reranker librariansrc shk3",
		"He said nothing at all.",
	} {
		var want []string
		for _, word := range strings.FieldsFunc(text, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}) {
			want = append(want, strings.Map(unicode.ToLower, word))
		}
		assert.Equalf(t, want, texts(tokensOf(t, text)),
			"%q: one token per run of letters and digits, as before", text)
	}
}
