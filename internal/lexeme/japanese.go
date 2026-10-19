package lexeme

import (
	"strings"
	"sync"
	"unicode"

	"github.com/ikawaha/kagome-dict/ipa"
	"github.com/ikawaha/kagome/v2/tokenizer"
)

// japanese is the analyser a run is offered to when part of it is written in a script that
// does not put spaces between its words.
//
// # Which runs it claims, and why that is not a language detector
//
// A run holding at least one character nonSpacingScript holds — the same table the run
// split itself reads, asked of the same runes, and recorded while they were decoded. The
// test is *does this run contain a character whose script does not delimit its words*, and
// nothing in it names a language, a script or a dictionary.
//
// It claimed a run containing KANA until 2026-09-09. Kana is written by one language and by
// no other, so that test was decisive where it fired — but it was silent everywhere else,
// and everywhere else is where the words are: "保持期間" has no kana and was bigrams,
// "MCP設定" has no kana and was bigrams across the join, "Shoka設定" likewise. A heading
// naming a product could not be found by that product's name.
//
// # Han is shared, and the answer to that is the analyser's verdict, not a narrower test
//
// A run of Han is not attributable by script to Japanese or to Chinese, which is the one
// genuinely undecidable case. The kana test declined to answer it by refusing the run; this
// one answers it by offering the run and letting the dictionary say. What IPADIC places, it
// places; what it returns UNKNOWN comes back here and is read from its own shape, which is
// the bigrams such a run had before any analyser existed. So the conservative treatment is
// still reached for what the dictionary does not know — reached by its verdict rather than
// by a rule guessing at a language, and a Chinese run's cost is measured in
// reports/2026-09-09-any-non-delimiting-character-claims-the-run.md §3 rather than avoided
// by a test that names it.
type japanese struct{}

func (japanese) claims(r run) bool { return r.nonSpacing }

// tokens analyses the run WHOLE and emits everything it divides it into.
//
// The whole run and not a part of it, which is the 2026-09-09 rule: a separator ends a run
// and a change of script does not, so "項目ANを実装" arrives here entire and IPADIC reads it
// against its own context. It follows that this analyser is asked about the Latin and the
// digits of a mixed run too, and that is deliberate: they are inside the run it claimed,
// they are the context its own tags were read against, and nothing else is in a position to
// say what they are.
//
// # A NEIGHBOURHOOD holding an unknown token has not been segmented
//
// The stream is divided into maximal stretches of tokens that carry a non-delimiting
// character AND ARE WRITTEN IN ONE SCRIPT. A stretch holding at least one token the
// dictionary could not place is ONE unknown stretch and is bigrammed WHOLE; a stretch it
// placed throughout is its words, each with its tag.
//
// It is the neighbourhood and not the unknown tokens alone, because the tokens beside an
// unknown are not evidence of anything. "文档检索系统" is one Chinese compound IPADIC has no
// entry for; three of its characters also exist in Japanese, so the dictionary matched them
// individually — 文 as 名詞,一般, 系 as 名詞,接尾 — and returned them as if they were words
// of this text. They were RECOGNISED, not understood. Joining only the unknowns left
// 文 索 系 as single ideographs, which is the over-matching term the bigram treatment exists
// to avoid; joining the neighbourhood gives the compound's five bigrams, which is what a
// language with no analyser is supposed to get. Measured in
// reports/2026-09-09-any-non-delimiting-character-claims-the-run.md §1.2 and closed in
// reports/2026-09-09-an-unknown-makes-its-neighbourhood-unknown.md.
//
// # A CHANGE OF SCRIPT ends a neighbourhood, because that is where the neighbours stop
// being evidence
//
// The rule above rests on one claim: a token beside an unknown is not evidence. That claim
// is true where the neighbours were matched by accident and false where they were understood,
// and the difference is visible in the script without asking which language anything is.
//
// 文档检索系统 is Han throughout. 文, 索 and 系 are Han characters that also happen to occur
// in Japanese, matched one at a time inside a compound the dictionary has no entry for — an
// accident of a shared script, and no evidence at all.
//
// リランカーの再ランク付けを有効にする is not one script. リランカー is katakana and unknown;
// の is HIRAGANA and came back 助詞,連体化. That is not an accident: a particle placed inside
// a sentence the dictionary otherwise segmented is the strongest evidence there is that the
// dictionary is the right one for this text. Joining the two threw it away, and the whole run
// became seventeen bigrams with its particles no longer dropped. Measured in
// reports/2026-09-09-an-unknown-makes-its-neighbourhood-unknown.md §3.1a.
//
// So a token in a different script from the one the stretch is accumulating ends it, placed
// or not. Han joins with Han, kana with kana of the same kind, Thai with Thai. HIRAGANA AND
// KATAKANA ARE TWO SCRIPTS here, which is what the standard says and also what the case
// wants: katakana is where a Japanese text puts the words a dictionary is least likely to
// hold, and hiragana is where it puts the grammar it always holds. Treating them as one would
// join the loanword to the particle beside it, which is the evidence this whole rule exists
// to keep. See scriptOf for how a token's script is decided and what a token in two of them
// gets.
//
// # What bounds a neighbourhood, and why a Latin stretch is never inside one
//
// A token carrying no non-delimiting character — "MCP", "AN", "Shoka", "2" — is a word of
// its own and ENDS the neighbourhood. It is never joined into a stretch and never
// bigrammed, whatever the dictionary said about it: "Shoka文档检索系统" is the word "shoka"
// and one six-character stretch, and "MCP設定" is "mcp" and the word 設定. So the label the
// wider run rule exists to keep is kept here too, and it keeps its own tag rather than being
// looked up in the closed-class list, which this path never consults.
//
// That test is made ONCE, on the token that would START a group, and the loop below does not
// repeat it: a token with no non-delimiting character is written either in a script of its
// own (Latin) or in none at all (a digit), and either way its script differs from the one the
// stretch is accumulating, so the script test ends the stretch first. The redundant condition
// was in the loop until 2026-09-09 and was removed when a break that deleted it walked past
// every pin — see the report of that date, §4.
//
// # What it still costs, said rather than discovered later
//
// A stretch reaches as far as the script does, so a compound the dictionary has not seen
// takes the tokens beside it IN THE SAME SCRIPT with it. "文档の設定を確認する" gives the
// bigram 文档 and then the words の 設定 を 確認 する; but a Han compound it misses next to a
// Han word it holds joins them both. That is the residual of the same trade, it is much
// narrower than it was, and it is recorded in manifest/open.md rather than worked around.
//
// The span is the token's byte position within the run plus where the run begins, so it is
// a span in the text the caller handed in. The surface is lower-cased per rune for the same
// reason splitScan is: the text a term is matched by and the bytes it occupies are two
// different things.
func (japanese) tokens(r run, yield func(Token) bool) bool {
	toks := analyzer().Analyze(r.text, tokenizer.Normal)
	word := func(t tokenizer.Token) bool {
		return yield(Token{
			Text:     strings.Map(unicode.ToLower, t.Surface),
			Off:      r.off + t.Position,
			Len:      len(t.Surface),
			Ordinary: droppedClass(t.POS()),
		})
	}
	for i := 0; i < len(toks); {
		switch t := toks[i]; {
		case t.Surface == "":
			i++
		case !nonDelimiting(t.Surface):
			i++
			if !word(t) {
				return false
			}
		default:
			id, single := scriptOf(t.Surface)
			j, unknown := i+1, t.Class == tokenizer.UNKNOWN
			for single && j < len(toks) && toks[j].Surface != "" {
				k, ok := scriptOf(toks[j].Surface)
				if !ok || k != id {
					break
				}
				unknown = unknown || toks[j].Class == tokenizer.UNKNOWN
				j++
			}
			if !unknown {
				for k := i; k < j; k++ {
					if !word(toks[k]) {
						return false
					}
				}
				i = j
				continue
			}
			from, to := t.Position, toks[j-1].Position+len(toks[j-1].Surface)
			if !bigrams(newRun(r.text[from:to], r.off+from), yield) {
				return false
			}
			i = j
		}
	}
	return true
}

// droppedClass is the whole of the rule for this tag set, and it is data rather than a
// parameter: there is no Tokens(text, rule), no SetStopwords and no WithRule. A caller
// cannot see which tags are dropped, cannot add one and cannot exempt a word — if it could,
// the boolean the seam carries would be redundant, because the rule would exist twice.
//
// It names what is DROPPED and keeps everything else, including everything the dictionary
// did not place. So a proper noun the corpus invented, an identifier and an unknown
// compound are all kept, which is what they were before this analyser existed.
//
// Only the TOP-LEVEL class is read. IPADIC's sub-classes distinguish 助詞,連体化 from
// 助詞,係助詞, and nothing here needs that distinction: both are particles, both go.
func droppedClass(pos []string) bool {
	if len(pos) == 0 {
		return false
	}
	switch pos[0] {
	case "助詞", "助動詞", "記号":
		return true
	}
	return false
}

// analyzer is the one construction per PROCESS.
//
// Not per project, not per store, not per search, and not a cache with a lifetime: a
// sync.Once with no eviction and no expiry, so there is no lifetime to get wrong. A
// deployment with four projects pays for the dictionary once.
//
// It fires on the first run that is claimed rather than at init, so a deployment whose
// documents are written wholly in scripts that space their words never builds it and never
// pays its resident memory. Since 2026-09-09 that is a narrower exemption than it was: the
// claim test is the script property rather than kana, so a corpus of Thai or of Chinese now
// builds it too. That is still one construction per process — it is the same Once — and it
// is invisible to every caller, which is the class of thing this package exists to hold.
//
// DictShrink and not Dict: the shrunk dictionary answers identically (it drops the
// contents used for printing a token's features in full, which nothing here reads) and
// costs a quarter of the resident memory.
var analyzer = sync.OnceValue(func() *tokenizer.Tokenizer {
	t, err := tokenizer.New(ipa.DictShrink(), tokenizer.OmitBosEos())
	if err != nil {
		// tokenizer.New fails on exactly one condition — a nil dictionary — and the
		// dictionary is a package we import. There is no run-time input here and
		// nothing a caller could have done differently, so there is nothing to
		// report to one: a seam that returned an error would be reporting a build.
		panic("lexeme: the analyser's own dictionary did not load: " + err.Error())
	}
	return t
})
