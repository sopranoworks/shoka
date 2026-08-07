package storage

import (
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tokenizing scripts that do not delimit words with whitespace (2026-08-08).
//
// The rule is the Unicode Line_Break property, not a list of scripts, and these tests are
// written to fail if it ever becomes a list: the scripts below are CHECKS on the property,
// and the two sides are asserted together so that "extend it for one more language" cannot
// pass silently.

// preTokenize is the tokenizer exactly as it was before this change. Every assertion that
// whitespace-delimited text is untouched is made against this rather than against a
// hand-written expectation, so it cannot drift.
func preTokenize(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// TestNonSpacing_ThePropertyPutsEachScriptOnTheRightSide is the check the directive names.
// It asserts the CLASSIFICATION, not the tokenizer, so a regression in the generated table
// is caught where it happens.
func TestNonSpacing_ThePropertyPutsEachScriptOnTheRightSide(t *testing.T) {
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

	// Scripts that DO delimit words with whitespace, including the two the directive
	// singles out as awkward: Hangul and Arabic space their words while binding affixes
	// tightly, and the property correctly leaves both alone.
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

// TestNonSpacing_WhitespaceDelimitedTextIsByteIdentical is the constraint that matters
// most: this change must be invisible to every recorded measurement.
func TestNonSpacing_WhitespaceDelimitedTextIsByteIdentical(t *testing.T) {
	for _, s := range []string{
		"Handler agent per Order",
		"handler_agent",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?",
		"MaxDepth=3 b7fb67c reports/2026-07-20-implement-sub-order-hierarchy-complete.md",
		"reapEmptyDir WithDirLock os.Remove",
		"  leading and   trailing   ",
		"", "   ", "---",
		"Здравствуй мир", "Γειά σου κόσμε", "مرحبا بالعالم", "שלום עולם", "김치 찌개 레시피",
		"नमस्ते दुनिया",
	} {
		assert.Equal(t, preTokenize(s), lexicalTokens(s),
			"whitespace-delimited text must tokenize exactly as before: %q", s)
	}
}

func TestNonSpacing_JapaneseBecomesSearchable(t *testing.T) {
	const title = "Handlerエージェントの実装"
	before := preTokenize(title)
	require.Equal(t, []string{"handlerエージェントの実装"}, before,
		"before: the whole run is one token, which no query can match")

	got := lexicalTokens(title)
	assert.Equal(t, "handler", got[0], "the Latin run keeps its own token")
	assert.Contains(t, got, "実装", "and the compound a reader would search for is a term")
	assert.NotContains(t, got, "handlerエージェントの実装", "the unmatched mega-token is gone")

	// A query in the same script produces terms the document has.
	q := lexicalTokens("実装")
	require.NotEmpty(t, q)
	for _, term := range q {
		assert.Contains(t, got, term, "every query term must be indexable from the document")
	}
}

// TestNonSpacing_ASecondScriptWithoutWordDelimiters is the test that distinguishes a
// property-based rule from a CJK-shaped one. Thai shares no block with Japanese.
func TestNonSpacing_ASecondScriptWithoutWordDelimiters(t *testing.T) {
	const doc = "ระบบค้นหาเอกสารของโครงการ" // "the project's document search system"
	require.Len(t, preTokenize(doc), 2,
		"before: the run collapses (and a vowel sign is even treated as a separator)")

	got := lexicalTokens(doc)
	assert.Greater(t, len(got), 10, "after: the run is indexable")
	for _, term := range lexicalTokens("ค้นหา") { // "search"
		assert.Contains(t, got, term, "a Thai query's terms must be present in the document")
	}
}

// TestNonSpacing_MixedStringsSplitAtTheBoundary: one string, both kinds of script, and the
// English half must behave exactly as if the other half were not there.
func TestNonSpacing_MixedStringsSplitAtTheBoundary(t *testing.T) {
	got := lexicalTokens("Rohrpostの実装 and the Order pipeline")
	assert.Equal(t, []string{"rohrpost"}, got[:1])
	assert.Subset(t, got, []string{"and", "the", "order", "pipeline"},
		"the English words are unaffected by the run beside them")
	assert.Subset(t, got, []string{"の実", "実装"}, "and the run beside them is indexed")
	assert.NotContains(t, got, "rohrpostの実装")
}

func TestNonSpacing_SingleCharacterRunIsStillATerm(t *testing.T) {
	assert.Equal(t, []string{"実"}, lexicalTokens("実"),
		"a one-character run must not be dropped")
	assert.Equal(t, []string{"a", "実", "b"}, lexicalTokens("a実b"))
}

func TestNonSpacing_BigramShape(t *testing.T) {
	assert.Equal(t, []string{"あい", "いう", "うえ", "えお"}, lexicalTokens("あいうえお"),
		"n-1 bigrams for a run of n")
	assert.Equal(t, []string{"あい"}, lexicalTokens("あい"))
}

// TestNonSpacing_QueryAndCorpusShareTheTokenizer: they are compared, so they must be
// produced by the same function. Asserted structurally rather than by inspection.
func TestNonSpacing_QueryAndCorpusShareTheTokenizer(t *testing.T) {
	const text = "Orderごとに選択できるか"
	doc := map[string]bool{}
	for _, tok := range lexicalTokens(text) {
		doc[tok] = true
	}
	for _, tok := range lexicalTokens("選択") {
		assert.True(t, doc[tok], "query term %q must be a document term", tok)
	}
}

// TestNonSpacing_DocumentLengthIsUnchangedByTheChange is the constraint that the fused
// rank table depends on. BM25 normalises by the corpus average length, so if a run's
// bigrams counted as length, indexing one document's Japanese would move the score of
// every English document in the corpus — which is exactly what the first version of this
// change did, moving 5 of the 13 recorded phrasing ranks.
func TestNonSpacing_DocumentLengthIsUnchangedByTheChange(t *testing.T) {
	for _, s := range []string{
		"Handler agent per Order",
		"handler_agent MaxDepth=3",
		"タグによるフィルタ・検索が可能である",
		"Rohrpostの実装 and the Order pipeline",
		"ระบบค้นหาเอกสาร",
		"", "   ", "--- ///",
		"김치 찌개 레시피", "مرحبا بالعالم",
	} {
		assert.Equal(t, len(preTokenize(s)), lexicalLength(s),
			"document length must be what it was before this change: %q", s)
	}
}
