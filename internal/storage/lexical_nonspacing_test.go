package storage

import (
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// TestNonSpacing_ThePropertyPutsEachScriptOnTheRightSide MOVED, 2026-09-09.
//
// It asserted, against unicode.Is(nonSpacingScript, r), that Han, both kana, the CJ
// characters, Thai, Lao, Khmer and Myanmar are on the no-delimiter side and that Latin,
// Cyrillic, Greek, Arabic, Hebrew, Hangul and Devanagari are not. Nothing about that claim
// has changed. The generated table it asserts against is now in internal/lexeme, where the
// run split is, and a syntax pin belongs in the package that holds what it inspects — so
// the assertion is unchanged, by name and line for line, in
// internal/lexeme.TestThePropertyPutsEachScriptOnTheRightSide. It is not deleted and it is
// not weakened.

// TestNonSpacing_WhitespaceDelimitedTextIsByteIdentical is the constraint that matters
// most: this change must be invisible to every recorded measurement.
func TestNonSpacing_WhitespaceDelimitedTextIsByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_WhitespaceDelimitedTextIsByteIdentical")()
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

// TestNonSpacing_JapaneseBecomesSearchable is unchanged in what it asserts and stronger in
// what it gets. It used to be satisfied by BIGRAMS of the run — the compound 実装 was a term
// because it happens to be two characters — and it is now satisfied by the analyser, which
// says 実装 is a word. The assertions did not move; what produces them did.
func TestNonSpacing_JapaneseBecomesSearchable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_JapaneseBecomesSearchable")()
	const title = "Handlerエージェントの実装"
	before := preTokenize(title)
	require.Equal(t, []string{"handlerエージェントの実装"}, before,
		"before: the whole run is one token, which no query can match")

	got := lexicalTokens(title)
	assert.Equal(t, "handler", got[0], "the Latin run keeps its own token")
	assert.Contains(t, got, "実装", "and the compound a reader would search for is a term")
	assert.NotContains(t, got, "handlerエージェントの実装", "the unmatched mega-token is gone")
	assert.Equal(t, []string{"handler", "エージェント", "の", "実装"}, got,
		"and it is now WORDS: the katakana compound whole, the particle its own token")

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
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_ASecondScriptWithoutWordDelimiters")()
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
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_MixedStringsSplitAtTheBoundary")()
	got := lexicalTokens("Rohrpostの実装 and the Order pipeline")
	assert.Equal(t, []string{"rohrpost"}, got[:1])
	assert.Subset(t, got, []string{"and", "the", "order", "pipeline"},
		"the English words are unaffected by the run beside them")
	// RE-PINNED 2026-09-09. It asserted the bigrams {"の実", "実装"}, which is what the
	// run yielded when nothing segmented it. "の実" spans a particle and the first half
	// of the noun after it and was never a word; the run is now segmented, so the terms
	// are the particle and the noun. What the pin is FOR — the run beside the English is
	// indexed, and the mega-token is gone — is unchanged.
	assert.Subset(t, got, []string{"の", "実装"}, "and the run beside them is indexed")
	assert.NotContains(t, got, "rohrpostの実装")
}

// TestNonSpacing_SingleCharacterRunIsStillATerm, RE-PINNED TWICE on 2026-09-09, and its
// second line is back where it started.
//
// It asserted []string{"a", "実", "b"} for "a実b" — three runs, because a change of script
// ended one. "A space is a boundary" made that text ONE run with no kana, which nothing
// claimed, so it became the bigrams []string{"a実", "実b"} and the pin said so. The claim
// test is the script property now, so the run IS claimed: IPADIC places 実 and returns "a"
// and "b" unknown, and each unknown stretch is Latin with nothing to divide, so each is one
// word. Same three terms, reached by the analyser instead of by a rule about scripts.
//
// What the case is FOR — a run of one character is a term and is not silently dropped — was
// never what moved, and it is asserted on the first line, on a run that really is one
// character.
func TestNonSpacing_SingleCharacterRunIsStillATerm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_SingleCharacterRunIsStillATerm")()
	assert.Equal(t, []string{"実"}, lexicalTokens("実"),
		"a one-character run must not be dropped")
	assert.Equal(t, []string{"a", "実", "b"}, lexicalTokens("a実b"),
		"one run, claimed, and the analyser divides it")
}

// TestNonSpacing_BigramShape MOVED and RE-PINNED, 2026-09-09.
//
// It asserted the bigram shape on "あいうえお": four overlapping pairs for a run of five.
// That run is now CLAIMED by an analyser, so the pin would be asserting that the analyser
// does not run — the opposite of what it was for. The property is unchanged and is pinned
// in internal/lexeme.TestBigramsAreWhatHappensWhenNoAnalyserAnswers, on Thai, which nothing
// claims: n-1 pairs for a run of n, and the run itself for a run of one. It is not deleted.
//
// What belongs HERE is that the seam's bigrams still reach this package's terms, which the
// Thai case below asserts through lexicalTokens.

// TestNonSpacing_QueryAndCorpusShareTheTokenizer: they are compared, so they must be
// produced by the same function. Asserted structurally rather than by inspection.
func TestNonSpacing_QueryAndCorpusShareTheTokenizer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNonSpacing_QueryAndCorpusShareTheTokenizer")()
	const text = "Orderごとに選択できるか"
	doc := map[string]bool{}
	for _, tok := range lexicalTokens(text) {
		doc[tok] = true
	}
	for _, tok := range lexicalTokens("選択") {
		assert.True(t, doc[tok], "query term %q must be a document term", tok)
	}
}

// TestAKanjiOnlyQueryStillMeetsTheDocumentItIsAbout, RE-PINNED 2026-09-09 (any
// non-delimiting character claims the run).
//
// # What it used to assert, and why that is no longer right
//
// It asserted that the two sides of the same search were analysed DIFFERENTLY: a run was
// claimed only if it contained kana, so a question typed as a bare kanji compound was a run
// with no kana and came out as bigrams — []string{"保持", "持期", "期間"} — while the same
// compound inside a sentence sat in a kana-bearing run and came out as words. It then
// counted how much recall survived that mismatch: two of the three question terms met the
// document and the straddling bigram had df 0.
//
// The mismatch is gone. The claim test is the script property, so a bare kanji compound is
// claimed exactly as the sentence around it is, and both sides produce the same words. The
// arithmetic the old pin relied on — that a two-kanji compound's single bigram happens to
// be the same string as its word — is no longer what carries recall; the two sides simply
// agree. The test keeps its subject and asserts the stronger property.
func TestAKanjiOnlyQueryStillMeetsTheDocumentItIsAbout(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAKanjiOnlyQueryStillMeetsTheDocumentItIsAbout")()
	doc := map[string]bool{}
	for _, tok := range lexicalTokens("この文書の保持期間は運用の記録に設定されている") {
		doc[tok] = true
	}
	assert.True(t, doc["保持"], "in the document the compound is a word")
	assert.True(t, doc["期間"], "and so is the one after it")

	q := lexicalTokens("保持期間")
	assert.Equal(t, []string{"保持", "期間"}, q,
		"and in the question it is the same two words, analysed by the same analyser")

	met := 0
	for _, tok := range q {
		if doc[tok] {
			met++
		}
	}
	assert.Equal(t, len(q), met,
		"EVERY question term meets the document; it was 2 of 3 while the sides disagreed")
}

// TestNonSpacing_DocumentLengthIsUnchangedByTheChange RE-PINNED, 2026-09-09, as
// TestDLAndTFAreInTheSameUnit.
//
// It asserted that lexicalLength equals the pre-2026-08-08 run count for every input,
// INCLUDING the ones with no word delimiters — that is, that dl stayed a count of
// letter-and-digit runs while tf counted the analyser's terms. Its reason was sound and is
// recorded in lexicalLength's own comment: BM25 normalises against the corpus average, so a
// change to how one script is counted reaches every other document's score, and counting
// terms instead moved five of thirteen recorded phrasing ranks on the rohrpost corpus.
//
// That is evidence the change moves ranks. It was never an argument that the two units
// should differ, and the argument that WAS given for the difference — that the bigrams of a
// run are overlapping views of one run rather than n-1 pieces of content — is refuted by
// tf, which counted them as n-1 pieces. So the pin is inverted: dl and tf must be in ONE
// unit, and the ranks move once, in the rebuild the schema bump requires.
//
// What survives unchanged is the half that was never about the unit: for text that IS
// whitespace-delimited, dl is still exactly the old run count, so no English document's
// length moved at all.
func TestDLAndTFAreInTheSameUnit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDLAndTFAreInTheSameUnit")()
	for _, s := range []string{
		"Handler agent per Order",
		"handler_agent MaxDepth=3",
		"タグによるフィルタ・検索が可能である",
		"Rohrpostの実装 and the Order pipeline",
		"ระบบค้นหาเอกสาร",
		"", "   ", "--- ///",
		"김치 찌개 레시피", "مرحبا بالعالم",
		"この文書の保持期間は運用の記録に設定されている",
	} {
		assert.Equal(t, len(lexicalTokens(s)), lexicalLength(s),
			"dl is the number of terms, which is what tf is summed over: %q", s)

		// And the same statement made where it decides something: through the one
		// derivation the write path, the sweep and the fallback walk all use.
		doc := lexicalDoc("x.md", []byte(s), recency.Unlanded())
		tf := 0
		for _, term := range doc.Terms {
			tf += term.Count
		}
		assert.Equal(t, tf, doc.DL,
			"a stored document's DL is the sum of its stored counts: %q", s)
	}

	// Whitespace-delimited text keeps the length it always had: this change moved no
	// English document's dl, and therefore moved avgdl only through the documents whose
	// unit was wrong.
	for _, s := range []string{
		"Handler agent per Order", "handler_agent MaxDepth=3",
		"김치 찌개 레시피", "مرحبا بالعالم", "", "   ", "--- ///",
	} {
		assert.Equal(t, len(preTokenize(s)), lexicalLength(s),
			"document length for whitespace-delimited text is what it was: %q", s)
	}
}
