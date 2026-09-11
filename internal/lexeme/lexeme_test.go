package lexeme

import (
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The conformance table, and the pins around it.
//
// # Why a table and not a description of the library
//
// It states the SEAM's behaviour, not kagome's. A second implementation is measured against
// it in a scratch module before anything is wired, which is how gse, kagome and prose were
// each measured; and an implementation that returned a tag inside Text would pass every
// import anchor internal/archlint carries and fail here, which is why the table is not
// optional.

// tokensOf collects the seam's output and checks the span invariant on every token, so no
// case below has to restate it.
func tokensOf(t *testing.T, text string) []Token {
	t.Helper()
	var out []Token
	for tok := range Tokens(text) {
		require.GreaterOrEqual(t, tok.Off, 0, "%q: a span begins inside the text", text)
		require.LessOrEqual(t, tok.End(), len(text), "%q: a span ends inside the text", text)
		require.Equal(t, strings.Map(unicode.ToLower, text[tok.Off:tok.End()]), tok.Text,
			"%q: the span names the bytes the term was made from", text)
		out = append(out, tok)
	}
	return out
}

func texts(toks []Token) []string {
	out := make([]string, 0, len(toks))
	for _, tk := range toks {
		out = append(out, tk.Text)
	}
	return out
}

func ordinaries(toks []Token) map[string]bool {
	out := map[string]bool{}
	for _, tk := range toks {
		out[tk.Text] = tk.Ordinary
	}
	return out
}

// TestTheConformanceTable is the seam's behaviour, stated once.
func TestTheConformanceTable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheConformanceTable")()
	for _, tc := range []struct {
		name  string
		text  string
		terms []string
		// ordinary is checked for the surfaces it names and for no others, so a case
		// can pin the flag where it is the point without pinning it everywhere.
		ordinary map[string]bool
	}{
		{
			name:  "English is one token per run of letters and digits",
			text:  "what is the retention policy for the audit trail",
			terms: []string{"what", "is", "the", "retention", "policy", "for", "the", "audit", "trail"},
			ordinary: map[string]bool{
				"is": true, "the": true, "for": true, "what": true,
				"retention": false, "policy": false, "audit": false, "trail": false,
			},
		},
		{
			name:  "an identifier is the words it is made of",
			text:  "handler_agent MaxDepth=3",
			terms: []string{"handler", "agent", "maxdepth", "3"},
		},
		{
			name: "a continuous Japanese sentence yields words",
			text: "この文書の保持期間は運用の記録に設定されている",
			terms: []string{"この", "文書", "の", "保持", "期間", "は", "運用", "の",
				"記録", "に", "設定", "さ", "れ", "て", "いる"},
			ordinary: map[string]bool{
				"の": true, "は": true, "に": true, "て": true,
				"文書": false, "保持": false, "期間": false, "運用": false, "記録": false, "設定": false,
			},
		},
		{
			name:     "a Latin run before a particle keeps its own token",
			text:     "Shokaの実装",
			terms:    []string{"shoka", "の", "実装"},
			ordinary: map[string]bool{"shoka": false, "の": true, "実装": false},
		},
		{
			name:     "and the particle after it is read in the whole run's context",
			text:     "MCPで設定する",
			terms:    []string{"mcp", "で", "設定", "する"},
			ordinary: map[string]bool{"mcp": false, "で": true, "設定": false, "する": false},
		},
		{
			name:  "quotation marks are separators, and the run between them is one run",
			text:  `He said "今日は良い天気ですね".`,
			terms: []string{"he", "said", "今日", "は", "良い", "天気", "です", "ね"},
			ordinary: map[string]bool{
				"he": true, "said": false, "今日": false, "は": true, "良い": false,
				"天気": false, "です": true, "ね": true,
			},
		},
		{
			name:  "a mixed line splits at every boundary",
			text:  "Rohrpostの実装 and the Order pipeline",
			terms: []string{"rohrpost", "の", "実装", "and", "the", "order", "pipeline"},
			ordinary: map[string]bool{
				"rohrpost": false, "の": true, "実装": false,
				"and": true, "the": true, "order": false, "pipeline": false,
			},
		},
		{
			name:  "a script no analyser answers for is bigrams",
			text:  "การเก็บ",
			terms: []string{"กา", "าร", "รเ", "เก", "ก็", "็บ"},
			ordinary: map[string]bool{
				"กา": false, "าร": false, "รเ": false, "เก": false, "ก็": false, "็บ": false,
			},
		},
		{
			// RE-PINNED 2026-09-09 (any non-delimiting character claims the run).
			// It asserted []string{"保持", "持期", "期間"} — the bigrams a run with
			// no kana got, because the claim test asked for kana and Han has
			// none. The claim test is the script property now, so this run
			// reaches the analyser and IPADIC places both compounds: 保持 is
			// 名詞,サ変接続 and 期間 is 名詞,一般. That is the case this change
			// exists for — the words of the sentence, indexed as words.
			name:     "a run with no kana is claimed, and its compounds are words",
			text:     "保持期間",
			terms:    []string{"保持", "期間"},
			ordinary: map[string]bool{"保持": false, "期間": false},
		},
		{
			// RE-PINNED TWICE on 2026-09-09, and it is back where it started.
			// It asserted []string{"a", "実", "b"} — three runs, because a change
			// of script ended one. "A space is a boundary" made it ONE run with no
			// kana, so it was unclaimed and bigrams: []string{"a実", "実b"}. Now
			// the run is claimed on the script property, IPADIC places 実 and
			// returns "a" and "b" UNKNOWN, and each unknown stretch is read from
			// its own shape — Latin with nothing to divide, so one word each.
			// Same three terms, reached by the analyser rather than by a rule
			// about scripts.
			name:  "a change of script does not end a run, and the analyser divides it",
			text:  "a実b",
			terms: []string{"a", "実", "b"},
		},
		{
			name:  "a run of one character is still a term",
			text:  "実",
			terms: []string{"実"},
		},
		{
			// The case the rule exists for. Under the previous split this was
			// 項目 / an / を実装, and "an" — a two-letter Latin run with no context,
			// spelled like an article — was dropped by the surface list. The run
			// reaches kagome whole now and IPADIC reads it 名詞,一般.
			name:     "a label inside a Japanese run survives",
			text:     "項目ANを実装",
			terms:    []string{"項目", "an", "を", "実装"},
			ordinary: map[string]bool{"項目": false, "an": false, "を": true, "実装": false},
		},
		{
			name:     "and so does one on either side of a particle",
			text:     "方式Aと方式B",
			terms:    []string{"方式", "a", "と", "方式", "b"},
			ordinary: map[string]bool{"方式": false, "a": false, "と": true, "b": false},
		},
		{
			// RE-PINNED 2026-09-09 (any non-delimiting character claims the run).
			// It asserted []string{"案a"} — one bigram across the join, because no
			// kana meant nothing claimed the run. The run is claimed now: IPADIC
			// places 案 as 名詞,一般 and returns "A" UNKNOWN, and a one-character
			// Latin stretch is one word. "a" is NOT Ordinary — the surface list
			// holds no one-letter surface at all, and the list is not consulted
			// for a stretch inside a run an analyser answered for.
			name:     "a label against Han is a term of its own",
			text:     "案A",
			terms:    []string{"案", "a"},
			ordinary: map[string]bool{"案": false, "a": false},
		},
		{
			// One kana is enough, and then every part of the run is placed.
			name:     "one kana anywhere in the run is enough",
			text:     "案Aの実装",
			terms:    []string{"案", "a", "の", "実装"},
			ordinary: map[string]bool{"案": false, "a": false, "の": true, "実装": false},
		},
		{
			name:  "the surface list is not restricted to English",
			text:  "der Aufbau des Systems und die Rohrpost",
			terms: []string{"der", "aufbau", "des", "systems", "und", "die", "rohrpost"},
			ordinary: map[string]bool{
				"der": true, "des": true, "und": true,
				"aufbau": false, "systems": false, "rohrpost": false,
				// die is a definite article in German and a verb in English, so the
				// intersection rule excludes it in both.
				"die": false,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tokensOf(t, tc.text)
			assert.Equal(t, tc.terms, texts(got))
			if tc.ordinary == nil {
				return
			}
			flags := ordinaries(got)
			for surface, want := range tc.ordinary {
				assert.Equalf(t, want, flags[surface], "Ordinary(%q)", surface)
			}
		})
	}
}

// TestATokenNothingPlacedIsNotOrdinary is the flag's own default, and it is the property
// that makes adopting an analyser for one script a change to that script alone: everything
// this package cannot place behaves exactly as it did before any analyser existed.
func TestATokenNothingPlacedIsNotOrdinary(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestATokenNothingPlacedIsNotOrdinary")()
	for _, text := range []string{
		"การเก็บรักษาเอกสาร",         // Thai — no analyser answers
		"ກອງປະຊຸມ",                   // Lao
		"ឯកសារ",                      // Khmer
		"စာရွက်စာတမ်း",               // Myanmar
		"保持期間",                       // Han: placed by the analyser, and 名詞 is not dropped
		"reranker librariansrc shk3", // words no list holds
	} {
		for _, tk := range tokensOf(t, text) {
			assert.Falsef(t, tk.Ordinary, "%q: %q was placed by nothing and must be kept", text, tk.Text)
		}
	}
}

// TestBigramsAreWhatHappensWhenNoAnalyserAnswers pins the shape on a script that reaches
// it, byte for byte.
//
// # What it used to assert, and why that moved
//
// It was TestNonSpacing_BigramShape in internal/storage and it asserted the shape on
// "あいうえお" — all hiragana. That run is now CLAIMED, and the pin would be asserting that
// the Japanese analyser does not run. The property it exists for — n-1 overlapping pairs
// for a run of n, and the run itself for a run of one — is unchanged and is pinned here on
// Thai, which no analyser claims.
func TestBigramsAreWhatHappensWhenNoAnalyserAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBigramsAreWhatHappensWhenNoAnalyserAnswers")()
	assert.Equal(t, []string{"กข", "ขค", "คง"}, texts(tokensOf(t, "กขคง")),
		"n-1 bigrams for a run of n")
	assert.Equal(t, []string{"กข"}, texts(tokensOf(t, "กข")))
	assert.Equal(t, []string{"ก"}, texts(tokensOf(t, "ก")),
		"a run of one is that run, not nothing")
}

// TestThePropertyPutsEachScriptOnTheRightSide is the classification, moved with the table it
// asserts about.
//
// # What it used to assert
//
// The same thing, in internal/storage, against the same generated table. It is here because
// the table is here; nothing about what it claims has changed. It asserts the
// CLASSIFICATION and not the tokenizer, so a regression in the generated table is caught
// where it happens.
func TestThePropertyPutsEachScriptOnTheRightSide(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThePropertyPutsEachScriptOnTheRightSide")()
	// Scripts without word delimiters. A rule that named CJK would miss the last four.
	for _, tc := range []struct {
		name string
		r    rune
	}{
		{"Han", '実'}, {"Hiragana", 'の'}, {"Katakana", 'ア'},
		{"Katakana small (Line_Break CJ)", 'ャ'}, {"prolonged sound mark (CJ)", 'ー'},
		{"Thai", 'ก'}, {"Thai vowel sign", 'ั'},
		{"Lao", 'ກ'}, {"Khmer", 'ក'}, {"Myanmar", 'က'},
	} {
		assert.True(t, unicode.Is(nonSpacingScript, tc.r),
			"%s %q must be treated as a script without word delimiters", tc.name, tc.r)
	}

	// Scripts that DO delimit words with whitespace, including the two that are awkward:
	// Hangul and Arabic space their words while binding affixes tightly, and the property
	// correctly leaves both alone.
	for _, tc := range []struct {
		name string
		r    rune
	}{
		{"Latin", 'a'}, {"Cyrillic", 'д'}, {"Greek", 'α'},
		{"Arabic", 'ا'}, {"Hebrew", 'א'},
		{"Hangul syllable", '한'}, {"Hangul jamo", 'ᄀ'},
		{"Devanagari", 'क'},
	} {
		assert.False(t, unicode.Is(nonSpacingScript, tc.r),
			"%s %q must keep the treatment it has today", tc.name, tc.r)
	}
}

// TestTheSurfaceListObeysItsOwnHeader is the file checking itself.
//
// Every surface the header's collision table names as EXCLUDED must be absent, and the
// exclusion classes it states must hold. This is not decoration: the first draft of the
// file listed "die", "no", "was", "sur", "sin", "ton" and "that" among its entries while its
// own header gave each of them as an example of what the intersection rule excludes.
func TestTheSurfaceListObeysItsOwnHeader(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSurfaceListObeysItsOwnHeader")()
	set := closedClass()
	require.Greater(t, len(set), 200, "the list loaded")

	for _, s := range []string{
		// the collision table, verbatim
		"die", "son", "was", "no", "a", "war", "hat", "den", "man", "sur", "par", "pas",
		"con", "sin", "era", "ser", "est", "este", "pelo", "sobre", "ton", "via",
		"it", "us", "os", "io", "ci", "eu",
		// the same rule inside one language
		"can", "will", "may", "might", "must", "like", "about", "that", "since",
		"down", "up", "out", "over", "past",
		// adverbs: the class is open, so it is not admitted
		"never", "only", "always", "very", "just", "also", "here", "there",
	} {
		assert.NotContainsf(t, set, s,
			"%q is named in the file's own header as excluded and is in the file", s)
	}

	for s := range set {
		assert.GreaterOrEqualf(t, len([]rune(s)), 2, "%q: a one-rune surface is never admitted", s)
		assert.Equalf(t, strings.Map(unicode.ToLower, s), s, "%q: entries are lower-cased", s)
	}

	// And the entries the directive names, present.
	for _, s := range []string{"the", "is", "for", "der", "les", "el", "di", "und", "de"} {
		assert.Containsf(t, set, s, "%q is a surface the list is for", s)
	}
	for _, s := range []string{"retention", "audit", "reranker"} {
		assert.NotContainsf(t, set, s, "%q is a subject word", s)
	}
}

// TestNothingOutsideTheSeamCanSeeATag is the field anchor, in the package that would have
// to grow the field.
//
// It is the compiler's job as much as this test's — Tokens' signature mentions no analyser
// type, so a caller cannot grow a dependency on one — but a FIELD is what would leak a tag
// without any signature changing, so the shape of Token is pinned by name.
func TestNothingOutsideTheSeamCanSeeATag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingOutsideTheSeamCanSeeATag")()
	var tok Token
	// Four fields, and these four. A fifth carrying a tag, a language, a dictionary, a
	// confidence or a lemma would make the boolean redundant and the rule exist twice.
	assert.Equal(t, "", tok.Text)
	assert.Equal(t, 0, tok.Off)
	assert.Equal(t, 0, tok.Len)
	assert.False(t, tok.Ordinary)
	assert.Equal(t, 4, reflect.TypeOf(tok).NumField(), "lexeme.Token has exactly four fields")
}
