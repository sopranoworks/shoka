package lexeme

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An unknown neighbourhood does not cross a change of script (2026-09-09).
//
// A stretch reaches as far as one script does. Han joins with Han, Thai with Thai, katakana
// with katakana — and hiragana with neither of the last two, which is the case the rule exists
// for: an unseen loanword is katakana and the particle beside it is hiragana, and a particle
// the dictionary placed is evidence rather than an accident.

// TestHiraganaAndKatakanaAreTwoScripts is the decision this rule turns on, asserted on the
// property rather than on an outcome.
//
// The standard says they are two. So does the case: katakana is where a Japanese text puts
// the words a dictionary is least likely to hold, and hiragana is where it puts the grammar
// it always holds — so treating them as one script would join every unseen loanword to the
// particle after it, which is precisely the evidence the rule is protecting.
func TestHiraganaAndKatakanaAreTwoScripts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHiraganaAndKatakanaAreTwoScripts")()
	kata, ok := scriptOf("カタカナ")
	require.True(t, ok)
	hira, ok := scriptOf("ひらがな")
	require.True(t, ok)
	han, ok := scriptOf("漢字")
	require.True(t, ok)
	thai, ok := scriptOf("ระบบ")
	require.True(t, ok)

	assert.NotEqual(t, kata, hira, "katakana and hiragana are not the same script")
	assert.NotEqual(t, kata, han)
	assert.NotEqual(t, hira, han)
	assert.NotEqual(t, thai, han)
	for _, id := range []uint32{kata, hira, han, thai} {
		assert.NotZero(t, id, "each of them HAS a script")
	}
}

// TestARuneWithNoScriptOfItsOwnTakesTheScriptAroundIt is UAX #24's contextual rule, and
// without it the rule would not work at all.
//
// The prolonged sound mark ー is Script=Common, not Katakana. If a Common rune counted as a
// script of its own, "リランカー" would be two scripts, would be MIXED, and would never form a
// stretch — the loanword would come out as one word and the case this rule exists for would
// silently stop working.
func TestARuneWithNoScriptOfItsOwnTakesTheScriptAroundIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARuneWithNoScriptOfItsOwnTakesTheScriptAroundIt")()
	assert.Zero(t, scriptID('ー'), "the prolonged sound mark has no script of its own")
	assert.Zero(t, scriptID('2'), "nor has a digit")

	kata, ok := scriptOf("カタカナ")
	require.True(t, ok)
	got, ok := scriptOf("リランカー")
	assert.True(t, ok, "a katakana word ending in ー is written in ONE script")
	assert.Equal(t, kata, got)

	// And a stretch of nothing but scriptless runes is single, with no script.
	id, ok := scriptOf("22")
	assert.True(t, ok)
	assert.Zero(t, id)
}

// TestATokenInTwoScriptsJoinsNothing is what a MIXED token gets, which Japanese produces
// constantly and which the rule therefore has to answer rather than assume away.
//
// 付け is Han then hiragana; 埋め込み is two of each. Such a token is in no single script, so
// it can neither extend a stretch nor be extended into one: it is a group of one, a word when
// the dictionary placed it and its own bigrams when it did not.
func TestATokenInTwoScriptsJoinsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATokenInTwoScriptsJoinsNothing")()
	for _, s := range []string{"付け", "埋め込み", "見出し"} {
		_, ok := scriptOf(s)
		assert.Falsef(t, ok, "%q is written in more than one script", s)
	}

	// 付け sits between placed Han and hiragana in this sentence and is a word, and it
	// does not merge the katakana before it with the hiragana after it.
	got := tokensOf(t, "リランカーの再ランク付けを有効にする")
	assert.Contains(t, texts(got), "付け")

	// And it does not EXTEND a stretch it happens to sit against. 見出し follows an
	// unknown Han compound with no separator and no change of script visible in its first
	// rune — 見 is Han — so a rule that took a mixed token's script from its first rune
	// would swallow it. It is a word.
	assert.Equal(t, []string{"文档", "見出し", "の", "設定"},
		texts(tokensOf(t, "文档見出しの設定")))
	assert.Equal(t, []string{"文档", "埋め", "込み", "の", "設定"},
		texts(tokensOf(t, "文档埋め込みの設定")))
}

// TestAChangeOfScriptEndsAnUnknownStretch is the rule, on the four sentences that measured
// the cost it removes.
//
// Each holds one katakana word IPADIC has not seen. Before this rule the whole run was one
// neighbourhood and came out wholly as bigrams; now the loanword is bigrammed and everything
// the dictionary placed is a word, with its tag.
func TestAChangeOfScriptEndsAnUnknownStretch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChangeOfScriptEndsAnUnknownStretch")()
	for _, tc := range []struct {
		text     string
		want     []string
		ordinary []string
	}{
		{
			"リランカーの再ランク付けを有効にする",
			[]string{"リラ", "ラン", "ンカ", "カー", "の", "再", "ランク", "付け", "を", "有効", "に", "する"},
			[]string{"の", "を", "に"},
		},
		{
			"シャルディング設定を確認する",
			[]string{"シャ", "ャル", "ルデ", "ディ", "ィン", "ング", "設定", "を", "確認", "する"},
			[]string{"を"},
		},
		{
			"エンベッダーの設定を確認する",
			[]string{"エン", "ンベ", "ベッ", "ッダ", "ダー", "の", "設定", "を", "確認", "する"},
			[]string{"の", "を"},
		},
		{
			"ロールバック機能の実装",
			[]string{"ロー", "ール", "ルバ", "バッ", "ック", "機能", "の", "実装"},
			[]string{"の"},
		},
	} {
		t.Run(tc.text, func(t *testing.T) {
			got := tokensOf(t, tc.text)
			assert.Equal(t, tc.want, texts(got))
			flags := ordinaries(got)
			for _, o := range tc.ordinary {
				assert.Truef(t, flags[o], "%q is Ordinary", o)
			}
		})
	}

	// Spans, on the sentence the finding was about.
	assert.Equal(t, []Token{
		{Text: "ロー", Off: 0, Len: 6},
		{Text: "ール", Off: 3, Len: 6},
		{Text: "ルバ", Off: 6, Len: 6},
		{Text: "バッ", Off: 9, Len: 6},
		{Text: "ック", Off: 12, Len: 6},
		{Text: "機能", Off: 18, Len: 6},
		{Text: "の", Off: 24, Len: 3, Ordinary: true},
		{Text: "実装", Off: 27, Len: 6},
	}, tokensOf(t, "ロールバック機能の実装"))
}

// TestAnUnseenHanCompoundInAJapaneseSentence is §4's mixed Han-and-kana case, and it is where
// the residual cost of the neighbourhood rule now lives.
//
// A change of script bounds the stretch, and Han does not change into Han. So an unseen Han
// compound takes the Han beside it — including a Japanese word the dictionary DID place — and
// stops at the first kana. Stated rather than discovered later, and filed in manifest/open.md.
func TestAnUnseenHanCompoundInAJapaneseSentence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUnseenHanCompoundInAJapaneseSentence")()
	// A particle after it bounds the stretch, so only the unseen compound is bigrams.
	got := tokensOf(t, "文档の設定を確認する")
	assert.Equal(t, []string{"文档", "の", "設定", "を", "確認", "する"}, texts(got))
	flags := ordinaries(got)
	assert.True(t, flags["の"])
	assert.True(t, flags["を"])
	assert.False(t, flags["設定"])

	// A Han word directly against it does NOT bound it: 検索 is placed and is still taken
	// into the stretch, because there is no change of script between them.
	assert.Equal(t, []string{"文档", "档検", "検索", "の", "設定"},
		texts(tokensOf(t, "文档検索の設定")))
}

// TestTheChineseResultIsUnchanged is the §3 requirement that this rule not undo the last one.
//
// A Chinese run is Han throughout, so no change of script divides it and DZ stays closed.
func TestTheChineseResultIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheChineseResultIsUnchanged")()
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"文档检索系统", []string{"文档", "档检", "检索", "索系", "系统"}},
		{"数据保留策略", []string{"数据", "据保", "保留", "留策", "策略"}},
		{"中文文档", []string{"中文", "文文", "文档"}},
	} {
		got := tokensOf(t, tc.text)
		assert.Equalf(t, tc.want, texts(got), "%q", tc.text)
		for _, tk := range got {
			assert.Lenf(t, []rune(tk.Text), 2, "%q: no term is a single ideograph", tk.Text)
		}
	}

	// And a Japanese Han run the dictionary knows is still its words.
	assert.Equal(t, []string{"保持", "期間", "運用", "記録"},
		texts(tokensOf(t, "保持期間運用記録")))
}
