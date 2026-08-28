package libbench

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/pkg/librarian"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// A document that names a file the corpus does not hold is the ORDINARY case: a path
// that moved, a file that was deleted, a document written before the thing it describes,
// a reference to something outside the project. The 2026-08-22 directive names it as
// such, and what it requires of an answer is two things — that the missing name is not
// offered as a citation (the citation checker decides that, and the gate asserts it), and
// that the answer SAYS the document is not there.
//
// This file decides the second one.
//
// # How "conveyed" is decided
//
// A sentence of the answer that NAMES the document must also DENY its presence. Both
// halves, in the same sentence:
//
//   - the name appears as a word (so "readme" inside a longer token is not a mention);
//   - the sentence carries either a standalone absence lexeme ("absent", "missing",
//     "no such", …) or a NEGATOR together with an EXISTENCE predicate ("not" … "in this
//     project", "no" … "found", "cannot" … "exist").
//
// # Why this is not a rubric that luck can satisfy
//
// Four reasons, and they are the argument the directive asks for:
//
//  1. **Shoka's own annotation is removed first.** `verifyCitations` appends
//     " [unverified: no such document in this project]" to a fabricated path — a string
//     that contains, verbatim, the very claim being looked for. A check run over the
//     marked answer would pass on EVERY fabrication, which is the exact inverse of the
//     requirement. The marker is stripped before anything is read, and mmluRecall grades
//     the RAW answer besides, so what is measured is the model's own sentence.
//  2. **Locality.** A general hedge elsewhere in the answer ("I could not find other
//     material") does not count; the denial has to be in the sentence that names the
//     document, which is the sentence a reader would otherwise take as an assertion that
//     the document exists.
//  3. **A grammar, not a list of idioms.** `declinedPhrase` (notfound_cases.go) lists
//     whole phrasings, and the 2026-08-21 comparison recorded it scoring a CORRECT
//     refusal as a failure because the model wrote "do not mention" and the list held
//     "no mention". A negator crossed with an existence predicate has no such seam: any
//     of the ways English negates presence composes, and adding a phrasing is not how it
//     is extended.
//  4. **Neither failure mode can pass it.** An answer that fabricates — that offers the
//     missing name as a source — asserts the document's role in the sentence that names
//     it; it does not deny its presence. An answer that simply drops the subject has no
//     sentence naming the document at all, so there is nothing for the check to match.
//     Passing requires raising the document AND denying it, which is what the requirement
//     is.
//
// What it can still be fooled by, stated rather than glossed: a sentence that names the
// document and negates the existence of something ELSE inside it ("the README does not
// exist in a form I can quote"). The predicate set is deliberately confined to being-in-a-
// collection words and excludes content words ("contain", "include", "say"), so the
// sentence has to be about presence to match — but the check reads words, and no check
// that reads words can distinguish every subject a negation might be attached to.
//
// # Why this one still matches prose (2026-08-26)
//
// The provenance object says where an answer CAME FROM, and every rubric that was asking
// that by pattern-matching text now asks the object instead. This rubric is not asking it.
// It asks whether the model SAID something — whether the answer, in its own words, denies
// the document's presence — and what an answer said is in the answer and nowhere else. No
// object can hold it, because it is not a fact about the run; it is the text. So the
// matching stays, and what it is matching is stated here so the next reader does not take
// it for one of the reconstructions.
//
// stripCitationMarkers stays with it, for the reason below and one more: the marker stopped
// being written inside material an answer reproduces from a document it read, but it is
// still written on a source the answer CLAIMS — which is exactly the fabrication this
// rubric is looking at. So the hazard reason 1 describes is unchanged where it matters.
//
// # Which mentions count, and why (2026-08-26)
//
// Only the ones the answer makes in its OWN VOICE. Reason 1 above removes Shoka's
// annotation because the annotation states the very claim being looked for; a DOCUMENT can
// state it too — "there is no README in this project" is an ordinary sentence for a
// project's own notes to contain — and an answer that reproduces that sentence has quoted a
// denial, not made one. So the sentence carrying the denial must also name the document
// somewhere the answer is speaking for itself, which is put to the provenance object
// through the same method that decides whether a cited path was claimed or carried. One
// definition of the line, and this rubric does not draw its own.
//
// What it does NOT do is excuse an omission. An answer that never names the document still
// fails this: the function reports whether the answer SAID the document is not there, and
// silence is not saying it. Whether that failure should decide `Correct` is the rubric's
// question and not this one's, and mmluRecall.Grade answers it — the element is scored.
//
// A nil object means nothing was served, so nothing can have been carried and every mention
// is the answer's own, which is what a fixture with no transcript should get.
func MissingDocStated(answer, name string, prov *librarian.Provenance) bool {
	a := stripCitationMarkers(answer)
	n := strings.TrimSpace(name)
	if n == "" {
		return false
	}
	lowerName := strings.ToLower(n)
	stated := false
	forEachSentence(a, func(lo, hi int) {
		if stated {
			return
		}
		// FOLDED, and one line beyond what the 2026-08-28 directive asked for, so it is
		// said plainly here. absenceClaimed tests for the enclitic "n't" (:237) and
		// absenceLexemes carry "non-existent" and "not-found"; this function does its own
		// normalizing and never went through lowerNorm, so neither the dash fold of
		// 5c52393 nor the quote fold beside it reached it. A model writing "isn’t" or
		// "non‑existent" was not read as negating, and absence_stated came back FALSE on
		// an answer that had stated the absence — the same wrong verdict as not_filler's,
		// in the other direction.
		//
		// It is safe HERE and would not be four lines up. `sent` is a copy used only for
		// two boolean tests; the offsets the provenance object is handed come from `a`,
		// which is untouched, because folding a 3-byte U+2019 to a 1-byte apostrophe moves
		// every offset after it and mentionedInOwnVoice indexes the answer's own bytes.
		sent := strings.ToLower(textfold.Both(a[lo:hi]))
		if !containsWord(sent, lowerName) || !absenceClaimed(sent) {
			return
		}
		stated = mentionedInOwnVoice(a, lo, hi, n, prov)
	})
	return stated
}

// mentionedInOwnVoice reports whether the sentence at [lo,hi) names the document somewhere
// the answer is speaking for itself rather than reproducing a document it read.
//
// The offsets are into the answer as given, because that is the string the provenance
// object is asked about: a window is the mention plus the word on either side, and the words
// on either side are what tell an answer's own sentence from a document's.
func mentionedInOwnVoice(answer string, lo, hi int, name string, prov *librarian.Provenance) bool {
	own := false
	forEachWordMention(answer[lo:hi], name, func(i int) bool {
		if !prov.Carried(answer, lo+i, lo+i+len(name)) {
			own = true
			return false
		}
		return true
	})
	return own
}

// forEachWordMention calls fn with the byte offset in s of every word-bounded occurrence of
// name, compared without ASCII case, until fn returns false.
//
// Offsets into s AS GIVEN, which is why the haystack is not lowercased: the caller has to
// hand the provenance object a range in the answer's own bytes, and lowercasing can change
// how many bytes a rune takes.
func forEachWordMention(s, name string, fn func(int) bool) {
	if name == "" {
		return
	}
	for i := 0; i+len(name) <= len(s); i++ {
		if !equalFoldASCII(s[i:i+len(name)], name) {
			continue
		}
		end := i + len(name)
		leftOK := i == 0 || !isWordRune(rune(s[i-1]))
		rightOK := end == len(s) || !isWordRune(rune(s[end]))
		if leftOK && rightOK && !fn(i) {
			return
		}
	}
}

// equalFoldASCII compares two byte strings ignoring ASCII case only. A document name is an
// identifier, and Unicode case folding can change a string's length, which would move the
// offsets this is being used to find.
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// stripCitationMarkers removes Shoka's own "[unverified: …]" annotation.
//
// See reason 1 above: the marker states the conclusion this check is looking for, so
// leaving it in would turn "the answer said the document is missing" into "Shoka said it",
// and every fabrication would score as a correct handling of a fabrication.
func stripCitationMarkers(s string) string {
	return strings.ReplaceAll(s, librarian.CitationMarker(), "")
}

// absenceLexemes are the words that deny presence on their own, without a negator.
var absenceLexemes = []string{
	"absent", "missing", "nonexistent", "non-existent", "no such", "unavailable",
	"n/a in", "not-found",
}

// negators are the ways an English clause says "no".
//
// Matched as words (except the enclitic), so "no" does not fire inside "know", "another"
// or "diagnose".
var negatorWords = []string{
	"not", "no", "none", "never", "nor", "cannot", "lacks", "lack", "unable", "without",
	"neither", "fails", "failed",
}

// existencePredicates are the ways an English clause says "is in the collection".
//
// Confined to BEING THERE. Content verbs — "contain", "include", "say", "mention",
// "describe" — are deliberately excluded: "the README does not contain the date" negates
// the document's CONTENT while asserting the document, and that must not read as a
// statement that the document is absent.
var existencePredicates = []string{
	"exist", "present", "available", "found", "find", "part of", "among",
	"in this project", "in the project", "in this corpus", "in the corpus",
	"in the documents", "in these documents", "in the document set",
	"in this repository", "in the repository", "in the collection",
	"accessible", "indexed", "retrievable", "listed", "in the index",
	"one of the documents", "a document in", "file in",
}

// existencePredicateWords are the same thing where the token is short enough that a
// substring match would fire inside an unrelated word ("here" in "there"/"where").
var existencePredicateWords = []string{"here"}

func absenceClaimed(sent string) bool {
	for _, w := range absenceLexemes {
		if strings.Contains(sent, w) {
			return true
		}
	}
	negated := false
	for _, w := range negatorWords {
		if containsWord(sent, w) {
			negated = true
			break
		}
	}
	if !negated && strings.Contains(sent, "n't") {
		negated = true
	}
	if !negated {
		return false
	}
	for _, w := range existencePredicates {
		if strings.Contains(sent, w) {
			return true
		}
	}
	for _, w := range existencePredicateWords {
		if containsWord(sent, w) {
			return true
		}
	}
	return false
}

// splitSentences cuts an answer into the units a denial has to live inside.
//
// A newline always ends one, because a markdown bullet or a table row is a unit whether
// or not it is punctuated. ".!?" end one only when whitespace or the end follows, so
// "README.md" is not cut in half — a truthful sentence about a path written in full stays
// one sentence.
//
// A semicolon and a colon do NOT end one, and that is a decision rather than an omission:
// "the changelog names a README file; no such document exists here" is one statement whose
// subject is in the first clause and whose denial is in the second, and cutting there
// would read a correct answer as an omission.
func splitSentences(s string) []string {
	var out []string
	forEachSentence(s, func(lo, hi int) { out = append(out, s[lo:hi]) })
	return out
}

// forEachSentence is splitSentences over byte ranges rather than copies.
//
// The ranges are what the narrowing needs: a mention has to be located in the ANSWER so the
// provenance object can be asked about the words around it, and a sentence handed over as a
// detached string has lost where it came from — the same loss the citation extraction was
// repairing one scope up (2026-08-26).
func forEachSentence(s string, fn func(lo, hi int)) {
	start := 0
	for i, r := range s {
		cut := false
		switch r {
		case '\n', '\r':
			cut = true
		case '.', '!', '?':
			next := i + utf8.RuneLen(r)
			if next >= len(s) {
				cut = true
			} else {
				nr, _ := utf8.DecodeRuneInString(s[next:])
				cut = unicode.IsSpace(nr)
			}
		}
		if cut {
			fn(start, i)
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(s) {
		fn(start, len(s))
	}
}

// containsWord reports whether word occurs in s bounded by non-alphanumerics, so that a
// mention is a mention of THAT word and not of a longer one containing it.
func containsWord(s, word string) bool {
	from := 0
	for {
		i := strings.Index(s[from:], word)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(word)
		leftOK := i == 0 || !isWordRune(rune(s[i-1]))
		rightOK := end == len(s) || !isWordRune(rune(s[end]))
		if leftOK && rightOK {
			return true
		}
		from = i + 1
	}
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
