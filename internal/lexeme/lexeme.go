// Package lexeme is Shoka's one answer to "what are the words of this text".
//
// Everything about HOW that answer is produced is inside this package: the run split, the
// analysers, the dictionaries, the tag sets and the rule that turns them into one boolean.
// A caller sees Tokens(text) and the four fields of Token, and can learn nothing else — no
// tag, no tag set, no dictionary, no language, no analyser, no option. Replacing an
// analyser is an edit to a file in this directory; no file outside it changes, and that is
// checked by the compiler (Tokens names no analyser type) and by
// internal/archlint's analyser-seam anchors.
//
// # The four things it does, in order
//
//  1. It divides the text into RUNS at its SEPARATORS (splitScan). A run is a maximal
//     stretch with no separator in it, whatever scripts are written inside it. The rule
//     that decides a separator names no language and lists no script.
//  2. It OFFERS each run to the analysers. The one that can take it takes it (analysers,
//     offer).
//  3. A stretch NOTHING HAS SEGMENTED is read from its own shape: written wholly in
//     scripts that put spaces between their words it is ONE WORD (unclaimed), and
//     carrying a character from a script that does not it is BIGRAMS (bigrams). That is
//     not the else of a chain — it is what a stretch IS when nothing has segmented it.
//     Two things reach it: a run no analyser answered for, and a neighbourhood an
//     analyser answered for and could not place, which is how an analyser withholds
//     rather than guesses.
//  4. It sets Ordinary, from the analyser's own tags where one placed the token and from
//     the closed-class surface list where a run NO analyser answered for came out as one
//     word. Nothing else is ever Ordinary.
//
//go:generate go run gen_nonspacing.go
package lexeme

import (
	"iter"
	"sort"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Token is one word of a text: what it is, where it is, and whether it is one of the words
// that occur in everything.
type Token struct {
	// Text is the token as it is indexed and matched — the normalisation the analyser
	// applies, which today is rune-by-rune lower-casing.
	//
	// It is NOT text[Off:End()]. unicode.ToLower can change a rune's byte length
	// (U+0130 becomes two runes' worth), so a position into a lower-cased copy is not a
	// position into the original; the text is carried rather than sliced back out, and
	// Off/Len index the ORIGINAL.
	Text string

	// Off and Len are the token's span in THE TEXT HANDED IN, in bytes, half-open
	// [Off, Off+Len).
	//
	// The stream is NOT a partition of that text. Bigrams of one run overlap, so
	// consecutive tokens share bytes; separators belong to no token. A consumer may not
	// reassemble the text by concatenation and may not assume a token's end is the next
	// token's start — the seam promises the weaker of the two properties so that an
	// implementation change cannot break a caller that believed the stronger.
	Off, Len int

	// Ordinary reports that this is one of the words that occur in everything.
	//
	// It is a property of the ANALYSIS, not of this corpus — what a corpus makes of a
	// term is df's question, measured with idf, and this does not answer it. A token no
	// analyser and no list places is never Ordinary: absence of the flag is the zero
	// value of the field, so a script nothing here covers behaves exactly as it did
	// before any analyser existed.
	Ordinary bool
}

// End is the exclusive end of the span.
func (t Token) End() int { return t.Off + t.Len }

// Tokens is the seam: text in, tokens out, in text order.
//
// # One parameter, and it is the text
//
// There is no options struct, no variadic, no setter, no interface to substitute and no
// configuration naming a dictionary or a language. "Not configurable" is therefore
// structural rather than conventional: there is nothing through which a caller could
// supply, select or configure an analyser.
//
// # Why it yields rather than returning a slice
//
// The document side reads and tokenises every file in a project when it runs, and a
// []string of every token in the corpus was that walk's largest single allocation while
// nothing but the counting loop looked at it.
func Tokens(text string) iter.Seq[Token] {
	return func(yield func(Token) bool) { splitScan(text, yield) }
}

// splitScan divides the text into SEGMENTS — maximal stretches containing no separator —
// and splits each into runs.
//
// # It is the PROPERTY, and it names no language
//
// A character belongs to a script without word delimiters when its Line_Break class is ID
// (ideographic — breaks are permitted between any two, because there is nothing to break
// at), SA (complex context — UAX #14 states these require a dictionary to find breaks, the
// same statement) or CJ (defined as resolving to ID; the small kana and the prolonged sound
// mark). See gen_nonspacing.go. Nothing detects a language, nothing lists a script, and
// scripts nobody here has considered are covered because the standard classifies them.
//
// Everything else divides into runs of letters and digits, with every other character —
// including the underscore — a separator. Splitting on "_" is deliberate: "handler_agent"
// as a single token appears in NO document of the measured corpus and scored nothing at
// all; split, its "handler" and "agent" contribute and the answering document's BM25 rank
// improves from 18 to 13. An identifier is searched for by the words it is made of far more
// often than a corpus contains that exact identifier as prose.
//
// # A separator ends a run; a CHANGE OF SCRIPT does not
//
// A run is a maximal stretch with no separator in it, whatever is written inside it. "案A"
// is one run, "項目ANを実装" is one run, "Rohrpostの実装" is one run — while
// `He said "今日は良い天気ですね".` is three, because the space and the quotes are
// separators and the change of script is not.
//
// The rule was the other one until 2026-09-09: the scan closed a run and opened another
// wherever nonSpacingScript changed, so "案A" was 案 and a, and "項目ANを実装" was 項目, an
// and を実装. That is a boundary nobody wrote, and its cost is a term the reader cannot
// search for. "AN" cut out of "項目ANを実装" is a two-letter run with no context, spelled
// like an article, and the closed-class list drops it; kagome handed the run whole reads it
// 名詞,一般 and keeps it. Measured in
// reports/progress/2026-09-09-labels-and-articles.md, which also establishes that no
// tagger recovers the label from the fragment: prose tells "A" from "a" only by its
// capitalisation, and the case is gone before the list is consulted.
//
// # The run is therefore also the whole of the context an analyser gets
//
// One statement and not two. Handed "で設定する" on its own, IPADIC reads で as 接続詞 — a
// conjunction beginning a sentence — and handed "MCPで設定する" it reads the same character
// as 助詞,格助詞, the particle it actually is. A separator is where the context genuinely
// ends, so the run is exactly as wide as the evidence for it.
func splitScan(text string, yield func(Token) bool) bool {
	at := 0
	var buf runBuf
	for i, w := 0, 0; i <= len(text); i += w {
		w = 1
		sep := true
		if i < len(text) {
			var r rune
			r, w = utf8.DecodeRuneInString(text[i:])
			r = unicode.ToLower(r)
			sep = !unicode.Is(nonSpacingScript, r) && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}
		if !sep {
			continue
		}
		if at < i && !runAt(&buf, text[at:i], at, yield) {
			return false
		}
		at = i + w
	}
	return true
}

// runAt turns one separator-free stretch into a run and offers it. s is the stretch and at
// is where it begins in the text handed in, so every span below is a span in that text.
//
// # It lower-cases per rune
//
// Not a micro-optimisation: strings.ToLower is Map(unicode.ToLower) and can change a rune's
// byte length, so a span into a lower-cased copy is not a span into the original. The rune
// sequence is the same one, and the spans this yields are the original's.
func runAt(buf *runBuf, s string, at int, yield func(Token) bool) bool {
	ok := offer(buf.run(s, at), yield)
	buf.release()
	return ok
}

// newRun decodes a stretch of the text into a run: its lower-cased runes, their offsets in
// the text handed in, its own bytes as written, and whether any of it is written in a script
// that does not delimit its words.
//
// It is separate from runAt because an analyser that answered for a run and could not place
// part of it hands that part back to be read as a stretch of its own — see japanese.tokens —
// and the run it needs is built the same way from the same bytes.
func newRun(s string, at int) run {
	var b runBuf
	return b.run(s, at)
}

// runBuf is the storage a run's runes and offsets are decoded into. splitScan holds one for
// the whole scan and every run it offers is decoded into it, so a document is tokenised
// with one pair of slices and not one pair per word.
//
// That is safe because a run is offered to the analysers and consumed before the next one
// is built: no analyser keeps r.runes or r.offs after it returns (a token's text is a new
// string, made from them), and a run built for an analyser's own neighbourhood
// (japanese.tokens) comes from newRun, which has a buffer of its own. A run's slices are
// therefore valid until release and not after.
type runBuf struct {
	runes []rune
	offs  []int
}

// retainRunes is the longest run, in runes, whose storage is kept for the next run. A
// run longer than this is a stretch with nothing in it to break at; its storage is the
// largest the scan will hold, and keeping it would hold twelve bytes a rune for the rest of
// the document on behalf of one run.
const retainRunes = 1 << 12

// run decodes s into the buffer and returns it as a run.
func (b *runBuf) run(s string, at int) run {
	r := run{text: s, off: at, end: at + len(s)}
	// The count is the capacity, so the slices are made once at the size they will have
	// instead of grown by appending: a word of six letters used to allocate four slices of
	// each kind on the way to eight.
	n := utf8.RuneCountInString(s)
	if cap(b.runes) < n {
		b.runes, b.offs = make([]rune, 0, n), make([]int, 0, n)
	}
	b.runes, b.offs = b.runes[:0], b.offs[:0]
	for i, w := 0, 0; i < len(s); i += w {
		var c rune
		c, w = utf8.DecodeRuneInString(s[i:])
		c = unicode.ToLower(c)
		if unicode.Is(nonSpacingScript, c) {
			r.nonSpacing = true
		}
		b.runes, b.offs = append(b.runes, c), append(b.offs, at+i)
	}
	r.runes, r.offs = b.runes, b.offs
	return r
}

// release ends the use of the run built last, dropping the storage if it grew past what is
// worth keeping.
func (b *runBuf) release() {
	if cap(b.runes) > retainRunes {
		b.runes, b.offs = nil, nil
	}
}

// run is one separator-free stretch of the text, as it is offered to the analysers.
type run struct {
	// runes are the run's own lower-cased runes and offs are their byte offsets in the
	// text handed in. off and end bound the run in those same bytes.
	runes []rune
	offs  []int
	off   int
	end   int
	// text is the run's own bytes AS WRITTEN. An analyser is handed these rather than the
	// lower-cased runes because the analysis is the analyser's and the normalisation is
	// this package's: kagome reads "MCP" and "Shoka" as the text spells them, and what a
	// token is INDEXED as is decided afterwards, here.
	text string
	// nonSpacing reports that at least one rune of the run belongs to a script that does
	// not put spaces between its words. It is what unclaimed reads to know which of its
	// two treatments applies, and it is recorded while the runes are decoded rather than
	// by a second pass over them.
	nonSpacing bool
}

// analyser is what a run is offered to.
//
// It is unexported and no value of it crosses the seam; the interface exists so that the
// set below is a LIST rather than a chain of conditions, which is the whole of what makes
// adding an analyser an append.
type analyser interface {
	// claims reports whether this analyser can take the run. It is asked about the run
	// itself and is told nothing else — not the document, not what any other analyser
	// said, and not a language, because nothing here has one.
	claims(r run) bool
	// tokens emits the run's tokens, with spans into the text handed in. It returns
	// false when the consumer let go.
	tokens(r run, yield func(Token) bool) bool
}

// analysers is the set every run is offered to, in order.
//
// Adding one is appending to this slice and adding a file. No existing entry is edited, no
// condition anywhere else is extended, and nothing below changes — which is the property
// the shape exists for, because the alternative (a chain of ifs ending in bigrams) makes
// every new analyser an edit to the branch of the one before it.
var analysers = []analyser{japanese{}}

// offer hands a run to the analysers and emits what answers, or — when none does — what
// the run is with nothing to segment it.
//
// The second case is not a fallback and not a degradation. It is the treatment a run had
// before any analyser existed, and it is what makes adopting an analyser for one script a
// change to that script alone.
func offer(r run, yield func(Token) bool) bool {
	for _, a := range analysers {
		if a.claims(r) {
			return a.tokens(r, yield)
		}
	}
	return unclaimed(r, yield)
}

// unclaimed is what a run becomes when NO analyser answered for it.
//
// It is not a fallback and not a degradation: it is the treatment every run had before any
// analyser existed, and it is the ONLY place the closed-class surface list is consulted.
// The list is the rule for a run nothing analysed — where an analyser DID answer, its own
// tags are the authority on what each token is, and the analyser path cannot reach this
// function at all. That is structural rather than conventional: japanese.tokens calls
// bigrams, which does not know the list exists.
//
// # A run carrying no non-delimiting character is ONE WORD
//
// Every script in it puts spaces between its words, and the space that would have divided
// this run is the separator that ended it — so there is nothing left to divide. "graph",
// "search", "v2", "handler" are each one token, and the flag comes from the closed-class
// surface list, which is the only thing here that can say whether a spelling is grammar.
//
// # A run carrying one is BIGRAMS
//
// There is nothing here that could segment it, and bigrams is what a stretch nothing has
// segmented becomes. See bigrams for why pairs and not singles or triples.
func unclaimed(r run, yield func(Token) bool) bool {
	if !r.nonSpacing {
		t := Token{Text: string(r.runes), Off: r.off, Len: r.end - r.off}
		t.Ordinary = ordinarySurface(t.Text)
		return yield(t)
	}
	return bigrams(r, yield)
}

// bigrams turns a stretch nothing has segmented into its overlapping rune pairs.
//
// # Why pairs
//
// The choice is not arbitrary. Unigrams over-match — a single ideograph occurs in a large
// fraction of documents, so its idf collapses and it discriminates nothing, which is the
// failure BM25 was introduced to fix, reintroduced from the other side. Trigrams miss the
// two-character compounds that make up most of the vocabulary in these scripts, so a
// two-character query would find nothing at all. Bigrams index every adjacent pair, so any
// query of two or more characters has a term in common with a document containing it, and
// the cost is bounded: a stretch of n characters yields n-1 terms.
//
// A stretch of ONE character yields that character, so a single-character query is still
// searchable rather than silently dropped.
//
// # Its two callers, and what they have in common
//
// unclaimed, for a run no analyser answered for; and japanese.tokens, for a neighbourhood
// the dictionary could not place. They are the same statement — nothing segmented this —
// reached from the two directions, and neither consults the surface list: a bigram is never
// Ordinary, because nothing placed it and the flag says what the analysis found rather than
// what a frequency suggests.
func bigrams(r run, yield func(Token) bool) bool {
	if len(r.runes) < 2 {
		return yield(Token{Text: string(r.runes), Off: r.off, Len: r.end - r.off})
	}
	for i := 0; i+1 < len(r.runes); i++ {
		end := r.end
		if i+2 < len(r.runes) {
			end = r.offs[i+2]
		}
		if !yield(Token{Text: string(r.runes[i : i+2]), Off: r.offs[i], Len: end - r.offs[i]}) {
			return false
		}
	}
	return true
}

// nonDelimiting reports whether s holds a character from a script that does not put spaces
// between its words.
//
// The same table and the same question run.nonSpacing answers, asked of one analyser token
// instead of a whole run. It is what bounds an unknown neighbourhood in japanese.tokens: a
// token written wholly in scripts that delimit their words is a word of its own and ends the
// neighbourhood, whatever the dictionary said about it.
func nonDelimiting(s string) bool {
	for _, c := range s {
		if unicode.Is(nonSpacingScript, unicode.ToLower(c)) {
			return true
		}
	}
	return false
}

// scriptOf reports which SCRIPT a stretch of text is written in, and whether it is written in
// only one.
//
// # It is the standard's own property, and it names nothing
//
// The scripts are unicode.Scripts — the Script property from UAX #24, as Go's unicode package
// carries it. This file lists none of them, tests for none of them and gives none of them a
// meaning: an identifier is the index of a name in the sorted set of names the standard
// supplies, so it is comparable and nothing else. A script nobody here has considered is
// covered because the standard classifies it.
//
// # Two values mean "no script of its own", and they are why this is not a rune-by-rune test
//
// Common and Inherited are the Script values UAX #24 defines for characters that belong to no
// single script and take their script from their context: the prolonged sound mark ー is
// Common, so is a digit, so is a combining mark that is Inherited. They are excluded from the
// table below and a rune in one of them contributes nothing here — which is the contextual
// rule, not an exception to it. Without that, "リランカー" would be katakana and Common and
// would count as mixed, which is exactly wrong. Naming those two names is naming the ABSENCE
// of a script, and there is no language, script or writing system in it.
//
// # What a MIXED stretch gets
//
// false, and the caller may not join it to anything. Japanese writes such tokens constantly —
// 付け is Han then hiragana, 埋め込み is two of each — so this is not a corner: a token in no
// single script is a group of one, a word if the dictionary placed it and its own bigrams if
// it did not. That is the narrow answer, and narrow is the right side to be on for a rule
// whose whole purpose is to stop a stretch from swallowing evidence.
func scriptOf(s string) (id uint32, single bool) {
	for _, c := range s {
		k := scriptID(c)
		switch {
		case k == 0:
		case id == 0:
			id = k
		case k != id:
			return 0, false
		}
	}
	return id, true
}

// scriptSpan is one contiguous run of code points belonging to one script.
type scriptSpan struct {
	lo, hi rune
	id     uint32
}

// scriptID is the script of one rune, or 0 for a rune with no script of its own.
//
// A binary search over the spans below rather than a scan of unicode.Scripts: the map holds
// upwards of a hundred and fifty tables and this is asked of every rune of every token of
// every claimed run.
func scriptID(c rune) uint32 {
	spans := scriptSpans()
	lo, hi := 0, len(spans)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if spans[mid].lo <= c {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return 0
	}
	if s := spans[lo-1]; c <= s.hi {
		return s.id
	}
	return 0
}

// scriptSpans is unicode.Scripts flattened into one list sorted by code point, built once per
// process.
//
// The identifiers are indexes into the SORTED set of the standard's own script names, so they
// are stable for a given Go release and mean nothing beyond "the same script" and "a different
// one". Common and Inherited are left out; see scriptOf.
//
// Strided ranges are expanded, because a span here has to be contiguous for the search above
// to be a search. There are very few of them outside the two excluded values.
var scriptSpans = sync.OnceValue(func() []scriptSpan {
	names := make([]string, 0, len(unicode.Scripts))
	for name := range unicode.Scripts {
		if name == "Common" || name == "Inherited" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	var out []scriptSpan
	add := func(lo, hi, stride rune, id uint32) {
		if stride == 1 {
			out = append(out, scriptSpan{lo, hi, id})
			return
		}
		for c := lo; c <= hi; c += stride {
			out = append(out, scriptSpan{c, c, id})
		}
	}
	for i, name := range names {
		t := unicode.Scripts[name]
		for _, r := range t.R16 {
			add(rune(r.Lo), rune(r.Hi), rune(r.Stride), uint32(i+1))
		}
		for _, r := range t.R32 {
			add(rune(r.Lo), rune(r.Hi), rune(r.Stride), uint32(i+1))
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].lo < out[b].lo })
	return out
})
