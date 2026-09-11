package lexeme

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Any non-delimiting character claims the run; what comes back unknown is bigrams
// (2026-09-09).
//
// The claim test stopped asking whether a run contains kana and started asking the run
// split's own table: does this run contain a character whose script does not delimit its
// words. So "保持期間", "MCP設定" and "Shoka設定" reach the analyser, which has no kana in
// them to find. What the dictionary places is a word; what it returns UNKNOWN is read from
// its own shape, which is how a script IPADIC knows nothing about still gets the bigrams it
// had before any analyser existed — by the analyser's verdict rather than by a rule naming
// a language.

// oldUnclaimed is the treatment a run got IMMEDIATELY BEFORE this change: no kana meant no
// analyser claimed it, so the whole run was read from its own shape.
//
// It is the package's own unclaimed, called on the whole run, so the "before" of every
// comparison below is COMPUTED from the code that still implements it rather than typed
// from memory — spans included, which is why it returns Tokens and not strings.
func oldUnclaimed(text string) []Token {
	var out []Token
	unclaimed(newRun(text, 0), func(t Token) bool { out = append(out, t); return true })
	return out
}

// TestAPureUndictionariedRunIsByteIdentical is the §2 requirement and the reason the join
// is written the way it is.
//
// Every one of these runs is now CLAIMED — Thai, Lao, Khmer and Myanmar are all scripts
// without word delimiters — and IPADIC places none of it. The whole run comes back as one
// maximal unknown stretch, so what terms is asked about is the same run, and the tokens are
// the same tokens: same text, same offsets, same lengths.
//
// The equality is on Tokens and not on their texts, so the spans are pinned here too.
func TestAPureUndictionariedRunIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAPureUndictionariedRunIsByteIdentical")()
	for _, text := range []string{
		"ระบบค้นหาเอกสารของโครงการ",
		"ກອງປະຊຸມແລະບົດລາຍງານ",
		"ឯកសារនិងរបាយការណ៍",
		"စာရွက်စာတမ်းများနှင့်အစီရင်ခံစာ",
		"ก",
		// RE-PINNED 2026-09-09 (a neighbourhood holding an unknown is one unknown
		// stretch): "ระบบ2" was a row here and asserted the four tokens
		// ระ ะบ บบ บ2 — one stretch across the Thai and the digit, because the
		// join was over consecutive UNKNOWN tokens and both were unknown. What
		// bounds a stretch is now the non-delimiting tokens, and "2" carries no
		// non-delimiting character, so it is a word of its own and ends the
		// neighbourhood. It is not a pure undictionaried run and never was; its
		// new shape is pinned in TestALatinOrDigitTokenBoundsTheNeighbourhood.
	} {
		require.True(t, japanese{}.claims(newRun(text, 0)), "%q is claimed", text)
		assert.Equalf(t, oldUnclaimed(text), tokensOf(t, text),
			"%q: claimed, unplaced, and therefore exactly what it was", text)
	}

	// And at an offset, so the spans are not accidentally right because the run starts
	// at zero.
	//
	// RE-PINNED 2026-09-09: the middle of this asserted {"บบ",10,6} {"บ2",13,4} — the
	// digit inside the stretch. The digit is a word of its own now, and the last Thai
	// bigram ends where it begins.
	const at = "the ระบบ2 report"
	got := tokensOf(t, at)
	assert.Equal(t, []Token{
		{Text: "the", Off: 0, Len: 3, Ordinary: true},
		{Text: "ระ", Off: 4, Len: 6},
		{Text: "ะบ", Off: 7, Len: 6},
		{Text: "บบ", Off: 10, Len: 6},
		{Text: "2", Off: 16, Len: 1},
		{Text: "report", Off: 18, Len: 6},
	}, got)
}

// TestARunWithNoKanaReachesTheAnalyser is the change itself: the four headings the goal
// names, and the compound that was bigrams.
//
// None of these has a kana in it. Every one of them was bigrams — "MCP設定" held no term
// "mcp" at all — and every one of them is now the words it is written with.
func TestARunWithNoKanaReachesTheAnalyser(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARunWithNoKanaReachesTheAnalyser")()
	for _, tc := range []struct {
		text string
		want []Token
	}{
		{"MCP設定", []Token{{Text: "mcp", Off: 0, Len: 3}, {Text: "設定", Off: 3, Len: 6}}},
		{"Shoka設定", []Token{{Text: "shoka", Off: 0, Len: 5}, {Text: "設定", Off: 5, Len: 6}}},
		{"Gekka実装", []Token{{Text: "gekka", Off: 0, Len: 5}, {Text: "実装", Off: 5, Len: 6}}},
		{"MCP接続", []Token{{Text: "mcp", Off: 0, Len: 3}, {Text: "接続", Off: 3, Len: 6}}},
		{"保持期間", []Token{{Text: "保持", Off: 0, Len: 6}, {Text: "期間", Off: 6, Len: 6}}},
		{"案A", []Token{{Text: "案", Off: 0, Len: 3}, {Text: "a", Off: 3, Len: 1}}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			require.False(t, strings.ContainsAny(tc.text, "あいうえおアイウエオのでを"),
				"the point of the case is that there is no kana in it")
			assert.Equal(t, tc.want, tokensOf(t, tc.text))
			assert.NotEqual(t, texts(oldUnclaimed(tc.text)), texts(tokensOf(t, tc.text)),
				"and it is not what one unclaimed run gave")
		})
	}

	// At an OFFSET, and through a separator, so that a placed token's span is pinned as a
	// span in the text handed in rather than in the run.
	assert.Equal(t, []Token{
		{Text: "see", Off: 0, Len: 3},
		{Text: "保持", Off: 4, Len: 6},
		{Text: "期間", Off: 10, Len: 6},
		{Text: "mcp", Off: 17, Len: 3},
		{Text: "設定", Off: 20, Len: 6},
		{Text: "now", Off: 27, Len: 3},
	}, tokensOf(t, "see 保持期間 MCP設定 now"))

	// The heading is findable by the product's name, which is the whole of the point.
	doc := map[string]bool{}
	for _, tk := range texts(tokensOf(t, "# Shoka設定 と MCP接続")) {
		doc[tk] = true
	}
	for _, q := range []string{"shoka", "mcp", "設定", "接続"} {
		assert.Truef(t, doc[q], "a question spelling %q meets the heading", q)
	}
}

// TestALatinOrDigitTokenBoundsTheNeighbourhood is the join, RE-PINNED 2026-09-09.
//
// # What it used to assert, and why that is no longer right
//
// It was TestAnUnknownStretchIsOneStretchAndAPlacedTokenEndsIt, and it asserted that the
// stretch was over consecutive UNKNOWN tokens and that ANY placed token ended one:
//
//	"文档检索系统" → 文 | 档检 | 索 | 系 | 统   (a bigram and four single ideographs)
//	"数据保留策略" → 数 | 据 | 保留 | 策略
//
// The stretch is over the NEIGHBOURHOOD now — a maximal stretch of non-delimiting tokens
// holding at least one unknown — because a placed token beside an unknown is not evidence of
// anything: 文, 索 and 系 exist in Japanese and were matched individually inside a Chinese
// compound IPADIC has no entry for. What still bounds a stretch, and what this test keeps its
// name for, is a token carrying no non-delimiting character.
func TestALatinOrDigitTokenBoundsTheNeighbourhood(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALatinOrDigitTokenBoundsTheNeighbourhood")()
	// Latin between two placed compounds: a word of its own, and it ends the
	// neighbourhood on both sides. Unchanged.
	assert.Equal(t, []Token{
		{Text: "保持", Off: 0, Len: 6},
		{Text: "abcde", Off: 6, Len: 5},
		{Text: "期間", Off: 11, Len: 6},
	}, tokensOf(t, "保持ABCDE期間"))

	// A digit does the same, which is where "ระบบ2" moved to. It asserted
	// {"ระ","ะบ","บบ","บ2"} in TestAPureUndictionariedRunIsByteIdentical until
	// 2026-09-09.
	assert.Equal(t, []Token{
		{Text: "ระ", Off: 0, Len: 6},
		{Text: "ะบ", Off: 3, Len: 6},
		{Text: "บบ", Off: 6, Len: 6},
		{Text: "2", Off: 12, Len: 1},
	}, tokensOf(t, "ระบบ2"))

	// And the Latin is not in any pair when a whole Chinese compound follows it.
	assert.Equal(t, []Token{
		{Text: "shoka", Off: 0, Len: 5},
		{Text: "文档", Off: 5, Len: 6},
		{Text: "档检", Off: 8, Len: 6},
		{Text: "检索", Off: 11, Len: 6},
		{Text: "索系", Off: 14, Len: 6},
		{Text: "系统", Off: 17, Len: 6},
	}, tokensOf(t, "Shoka文档检索系统"))
}

// TestANeighbourhoodHoldingAnUnknownIsOneStretch is the rule this file's join was rewritten
// for, and TestAHanRunIPADICReadsAsJapaneseIsWordsAndUnigrams is what it replaces.
//
// # What that test asserted, and why it is gone as an assertion
//
// It pinned the defect AS MEASURED: a Chinese run came out as a mixture of words and
// UNIGRAMS — `文 档检 索 系 统`, four of five terms a single ideograph — and it counted them,
// so that the day something changed it, the pin would say so. This is that day. The
// measurement it recorded is kept below as the "was" column, computed rather than typed, and
// the count it made is inverted: NO term is a single ideograph now.
func TestANeighbourhoodHoldingAnUnknownIsOneStretch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANeighbourhoodHoldingAnUnknownIsOneStretch")()
	for _, tc := range []struct {
		text   string
		joined []string // one unclaimed run, computed: what a script with no analyser gets
		now    []string
	}{
		{"文档检索系统", []string{"文档", "档检", "检索", "索系", "系统"},
			[]string{"文档", "档检", "检索", "索系", "系统"}},
		{"数据保留策略", []string{"数据", "据保", "保留", "留策", "策略"},
			[]string{"数据", "据保", "保留", "留策", "策略"}},
		// One unknown at the trailing EDGE of the neighbourhood, with three
		// placed tokens before it: 中, 文 and 文 are all KNOWN and all of them
		// are in the stretch.
		{"中文文档", []string{"中文", "文文", "文档"}, []string{"中文", "文文", "文档"}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.joined, texts(oldUnclaimed(tc.text)),
				"what a run nothing answered for gets")
			got := tokensOf(t, tc.text)
			assert.Equal(t, tc.now, texts(got),
				"and a neighbourhood the dictionary could not place gets the same")
			for _, tk := range got {
				assert.Lenf(t, []rune(tk.Text), 2,
					"%q: no term is a single ideograph", tk.Text)
				assert.False(t, tk.Ordinary, "and a bigram is never Ordinary")
			}
		})
	}

	// Spans, on the compound the finding was about.
	assert.Equal(t, []Token{
		{Text: "文档", Off: 0, Len: 6},
		{Text: "档检", Off: 3, Len: 6},
		{Text: "检索", Off: 6, Len: 6},
		{Text: "索系", Off: 9, Len: 6},
		{Text: "系统", Off: 12, Len: 6},
	}, tokensOf(t, "文档检索系统"))

	// A single unknown at the EDGE of a neighbourhood still takes the placed tokens
	// beside it: 据 is unknown and 数, 保留 and 策略 were placed, and the whole of it is
	// one stretch. Joining only the unknown left 据 a single ideograph and kept two
	// Japanese readings of a Chinese sentence.
	assert.Equal(t, []string{"数据", "据保", "保留", "留策", "策略"},
		texts(tokensOf(t, "数据保留策略")))
}

// TestANeighbourhoodWithNoUnknownIsWords is the other half of the rule, and it is what keeps
// Japanese working.
//
// Nothing about a run the dictionary placed throughout has changed: it is its words, with
// their tags, and the particles are still Ordinary.
func TestANeighbourhoodWithNoUnknownIsWords(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANeighbourhoodWithNoUnknownIsWords")()
	assert.Equal(t, []Token{
		{Text: "保持", Off: 0, Len: 6},
		{Text: "期間", Off: 6, Len: 6},
		{Text: "運用", Off: 12, Len: 6},
		{Text: "記録", Off: 18, Len: 6},
	}, tokensOf(t, "保持期間運用記録"))

	got := tokensOf(t, "ベクトル検索の埋め込みを再構築する")
	assert.Equal(t, []string{"ベクトル", "検索", "の", "埋め込み", "を", "再", "構築", "する"},
		texts(got))
	flags := ordinaries(got)
	assert.True(t, flags["の"], "and the particles are still dropped by their tags")
	assert.True(t, flags["を"])
	assert.False(t, flags["検索"])
}

// TestAnUnseenCompoundTakesOnlyItsOwnScriptWithIt, RE-PINNED 2026-09-09 (an unknown
// neighbourhood does not cross a change of script).
//
// # What it used to assert, and why that is no longer right
//
// It was TestAnUnseenJapaneseCompoundTakesItsRunWithIt, and it asserted the cost of the
// neighbourhood join on Japanese: "リランカーの再ランク付けを有効にする" came out as
// SEVENTEEN bigrams and no words at all, because one unknown token joined the eight placed
// ones beside it. It asserted the count, asserted every term was two runes, and asserted that
// no token was Ordinary — "no particle is dropped, because none was placed".
//
// The premise it rested on was that the rule could not tell an accidental neighbour from a
// real one. It can: リランカー is KATAKANA and の is HIRAGANA, and a change of script now ends
// a stretch. So the loanword is bigrammed alone and the sentence keeps its words and its
// dropped particles. The old assertion is kept below as what the run is NOT.
func TestAnUnseenCompoundTakesOnlyItsOwnScriptWithIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnseenCompoundTakesOnlyItsOwnScriptWithIt")()
	const s = "リランカーの再ランク付けを有効にする"
	got := tokensOf(t, s)

	assert.Equal(t, []string{
		"リラ", "ラン", "ンカ", "カー", // the unknown katakana word, and only it
		"の", "再", "ランク", "付け", "を", "有効", "に", "する",
	}, texts(got))

	flags := ordinaries(got)
	for _, particle := range []string{"の", "を", "に"} {
		assert.Truef(t, flags[particle], "%q is Ordinary again", particle)
	}
	assert.False(t, flags["有効"])
	assert.False(t, flags["リラ"], "and a bigram is never Ordinary")

	assert.NotEqual(t, len([]rune(s))-1, len(got),
		"it is NOT the n-1 bigrams of the whole run, which is what it was until this rule")

	// The same run without the unseen compound is unchanged, as it was before.
	assert.Equal(t, []string{"の", "再", "ランク", "付け", "を", "有効", "に", "する"},
		texts(tokensOf(t, "の再ランク付けを有効にする")))
}

// TestARunThatSpacesItsWordsIsNotOffered is the other side of the claim test.
//
// A run with no non-delimiting character in it never reaches an analyser at all, so the
// closed-class surface list is still what decides its flag and nothing about Latin text has
// moved. The claim is asserted on claims itself and not only on the output, because "it
// happens to come out the same" and "it is not offered" are different statements and the
// second is the one §2 requires.
func TestARunThatSpacesItsWordsIsNotOffered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARunThatSpacesItsWordsIsNotOffered")()
	for _, word := range []string{"retention", "MCP", "handler", "v2", "the", "an", "a", "123"} {
		assert.Falsef(t, japanese{}.claims(newRun(word, 0)), "%q is not offered", word)
	}

	got := tokensOf(t, "what is the retention policy for MCP")
	assert.Equal(t, []string{"what", "is", "the", "retention", "policy", "for", "mcp"},
		texts(got))
	flags := ordinaries(got)
	assert.True(t, flags["the"], "and the surface list still decides the flag")
	assert.True(t, flags["is"])
	assert.False(t, flags["retention"])
	assert.False(t, flags["mcp"])
}

// TestTheSurfaceListIsNotConsultedInsideAClaimedRun is the rule that keeps the label.
//
// "an" is in the closed-class list as an article. Inside "項目ANを実装" the analyser read
// the run, could not place "AN", and that verdict is the authority — an analyser that
// answered for the run has already been asked what the token is. Asking the list a second
// question would take the label back out, which is the loss the run split was widened to
// prevent.
func TestTheSurfaceListIsNotConsultedInsideAClaimedRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSurfaceListIsNotConsultedInsideAClaimedRun")()
	require.True(t, ordinarySurface("an"), "the list holds it")

	got := tokensOf(t, "項目ANを実装")
	assert.Equal(t, []string{"項目", "an", "を", "実装"}, texts(got))
	assert.False(t, ordinaries(got)["an"],
		"and inside a claimed run it is a term, because the analyser is what answered")

	// Outside one, the list is still asked and still says yes. That is DY in
	// manifest/open.md and this change does not touch it.
	got = tokensOf(t, "項目 AN")
	assert.Equal(t, []string{"項目", "an"}, texts(got))
	assert.True(t, ordinaries(got)["an"],
		"a run of its own is a run no analyser answered for, and the list decides it")
}

// TestTheParticleIsStillReadAgainstItsRun pins that nothing about the run's own context
// moved, which is the previous change and is easy to lose while editing the same function.
func TestTheParticleIsStillReadAgainstItsRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheParticleIsStillReadAgainstItsRun")()
	got := tokensOf(t, "MCPで設定する")
	assert.Equal(t, []Token{
		{Text: "mcp", Off: 0, Len: 3},
		{Text: "で", Off: 3, Len: 3, Ordinary: true},
		{Text: "設定", Off: 6, Len: 6},
		{Text: "する", Off: 12, Len: 6},
	}, got)
}

// TestNothingConsultsKana is §4's grep, as a test rather than as a sentence in a report.
//
// The claim test was "does this run contain a kana" and is now the script property, and the
// property is what every other rule in this package reads. A file here that names a kana
// range is either the old test coming back or a new rule about one language, and both are
// the thing this directive removed.
func TestNothingConsultsKana(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingConsultsKana")()
	names, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, names)
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		require.NoError(t, err)
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			assert.NotContainsf(t, line, "unicode.Hiragana", "%s consults kana", name)
			assert.NotContainsf(t, line, "unicode.Katakana", "%s consults kana", name)
		}
	}
}
