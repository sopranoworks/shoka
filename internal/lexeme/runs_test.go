package lexeme

import (
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A space is a boundary; a change of script is not.
//
// A run is a maximal stretch of the text with no separator in it. What ends a run is
// a separator — the separator rule is lexicalScan's own —
// and a change of script does not end one.

// preRuns is a run SPLIT in which a run ends wherever
// nonSpacingScript changes. It takes text with no separators in it, which is all it and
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
	// Any non-delimiting character claims the run, and IPADIC divides it, so the
	// TERMS of "案A" and of "案 A" agree. What shows the separator rule
	// is not this pair, so the pair below shows it instead.
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案A")),
		"no separator: one run, and the analyser divides it")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案 A")), "a space ends a run")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案,A")), "so does punctuation")
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案_A")),
		"and so does the underscore, which is a separator and is not changed here")

	// Where the boundary still shows, in two ways that are not about which characters
	// come out.
	//
	// A digit carries no non-delimiting character, so it bounds the
	// neighbourhood with or without a separator, and "ระบบ2" and "ระบบ 2" agree. The
	// pair below shows the boundary on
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

// TestTheSeparatorSetIsUnchanged pins what a separator IS, because the temptation when
// moving the boundary rule is to move this with it.
//
// It is lexicalScan's own rule: a letter or a digit or a character of a
// script without word delimiters continues a run, and everything else ends one. The
// underscore is on the ending side deliberately — splitting "handler_agent" into its two
// words is a decision explained in splitScan's own comment.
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
// ONE non-delimiting character anywhere in a run
// is enough to hand the whole run to the analyser: the
// claim rule does not ask about kana.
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

	// Any non-delimiting character claims the run. The claim test
	// is the script property, so "案A", with no kana at all, and "案Aの実装" are both
	// claimed and both divided.
	assert.Equal(t, []string{"案", "a"}, texts(tokensOf(t, "案A")),
		"no kana at all, and it is claimed on the script property")
	assert.Equal(t, []string{"案", "a", "の", "実装"}, texts(tokensOf(t, "案Aの実装")),
		"and every part of the run is placed, the Latin included")

	// Han is claimed, and the
	// undecidable case is answered by the dictionary's verdict rather than by
	// refusing the run.
	assert.Equal(t, []string{"保持", "期間"}, texts(tokensOf(t, "保持期間")),
		"a run of Han is claimed, and IPADIC places both compounds")
}

// TestAPureUndictionariedScriptIsByteIdentical is computed against the old rule rather than
// against a hand-written expectation.
//
// A run written wholly in a script no analyser answers for is one run under either split,
// so its bigrams are the same under both. This holds
// unconditionally.
func TestAPureUndictionariedScriptIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPureUndictionariedScriptIsByteIdentical")()
	for _, text := range []string{
		"ระบบค้นหาเอกสารของโครงการ",
		"ກອງປະຊຸມແລະບົດລາຍງານ",
		"ឯកសារនិងរបាយការណ៍",
		"စာရွက်စာတမ်းများနှင့်အစီရင်ခံစာ",
		// "保持期間運用記録" is not in this list: it is not undictionaried. IPADIC
		// holds all four compounds, so it is placed as four words rather than
		// bigrammed, and asserting it here would be asserting that the analyser
		// does not run. What the Han case does is pinned in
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

// TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch is the counterpart of
// TestAPureUndictionariedScriptIsByteIdentical.
//
// # Why it lives here
//
// A run that carries a non-delimiting character and no kana, read without an analyser,
// is bigrams over the WHOLE run, so the
// bigrams cross the script join: "MCP設定" would be mc, cp, p設, 設定 and hold no term
// "mcp".
//
// That cost is not paid: every one of those runs is
// claimed, IPADIC divides it, and the join is crossed ONLY inside a maximal stretch it
// returned UNKNOWN. The final assertion holds that "mcp" is a term.
func TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBigramsCrossTheJoinOnlyInsideAnUnknownStretch")()
	for _, tc := range []struct {
		text   string
		split  []string // the run split by change of script, computed
		joined []string // one run, unclaimed — what this replaces, computed
		now    []string
	}{
		{"MCP設定", []string{"mcp", "設定"}, []string{"mc", "cp", "p設", "設定"}, []string{"mcp", "設定"}},
		{"案A", []string{"案", "a"}, []string{"案a"}, []string{"案", "a"}},
		{"a実b", []string{"a", "実", "b"}, []string{"a実", "実b"}, []string{"a", "実", "b"}},
		// IPADIC returns both the Thai and the digit UNKNOWN, but the join is over
		// the non-delimiting neighbourhood,
		// and the digit is not in it — so nothing crosses the join here,
		// and the run split's own column is what it gives.
		{"ระบบ2", []string{"ระ", "ะบ", "บบ", "2"}, []string{"ระ", "ะบ", "บบ", "บ2"}, []string{"ระ", "ะบ", "บบ", "2"}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.split, preSplit(tc.text), "what the run split gave")
			assert.Equal(t, tc.joined, texts(oldUnclaimed(tc.text)),
				"what one unclaimed run gave, which is what this replaces")
			assert.Equal(t, tc.now, texts(tokensOf(t, tc.text)), "what this rule gives")
		})
	}

	// The retrieval consequence: the
	// question and the document are tokenised by the same function, and "MCP" alone is
	// one of the document's terms.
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

// TestASpaceDelimitedTextIsUnchangedTermForTerm: the boundary rule matters only
// inside a run with no separator in it, so text
// that separates its words has the same terms with or without it.
func TestASpaceDelimitedTextIsUnchangedTermForTerm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASpaceDelimitedTextIsUnchangedTermForTerm")()
	for _, text := range []string{
		"what is the retention policy for the audit trail",
		"der Aufbau des Systems und die Gantry",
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
