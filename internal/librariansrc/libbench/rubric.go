package libbench

// A rubric's prose elements, declared as data.
//
// # What this is for
//
// Every case grades an answer by asking a handful of substring questions of its text:
// does it give the date, does it name the tool, does it carry the decoy's words. Until
// 2026-08-26 each of those questions was written inline in a Grade method, which made
// them impossible to ask of anything except an answer — so nobody had ever asked them
// of the CORPUS, and `ef913d7` §8.1 found by accident what that cost: `mmlu-multifact`
// graded `reimpl` on the substring "updated" and `reimpl_date` on "july 7", and
// status/vector-rebuild.md — an unrelated document the same question retrieves, inside
// the read window — says "the updated nomic-embed-text-v1.5 embedding model" and "in
// progress as of July 7, 2026". An answer that never accounted for the re-implementation
// could be graded Correct on that coincidence, and nobody could state what the gate had
// been proving.
//
// The rule it is checked against is one sentence: **an element is satisfied by its
// subject and by nothing else in the corpus it grades.** Two documents satisfying it
// means it can pass on an answer that drew on the other one — which is not a weaker
// test, it is a test of something nobody chose.
//
// So the elements are declared here as values with their predicates attached, Grade
// applies them, and the check (elementcheck.go) runs THE SAME predicate over each
// document of the corpus the case builds. The check cannot drift from what the rubric
// does, because there is only one predicate.
//
// # Kinds
//
// An element either has a corpus document as its subject or it does not, and that is
// the whole classification:
//
//   - A SUBJECT element asserts that the answer carries something a particular document
//     says (`date`, `tool`, `revert`), or — negated — that it does NOT carry what a
//     particular document says (`decoy_absent`). Exactly one document must satisfy its
//     predicate. This is what the check checks.
//   - A FORM element is a property of the answer as an artifact: non-empty, free of
//     control-token leaks, not the content-free greeting filler. No document is its
//     subject, the corpus cannot answer for it, and the check leaves it alone.
//
// A subject element names its document's path, so the check can say not merely that one
// document satisfies it but that the one that does is the one it is about. The paths are
// the constants the corpus is built from — not a second spelling of them.
//
// # Two rules, and the second one is the one that gets forgotten
//
// If you are writing a new element, it has to satisfy both of these, and each is checked
// (elementcheck.go):
//
//  1. **Its subject satisfies it, and nothing else in the corpus does.** An element two
//     documents satisfy can pass on an answer that drew on the other one, which is not a
//     weaker test — it is a test of something nobody chose.
//  2. **Its subject REACHES THE ANSWERER**, into the window that serves — not the window
//     that retrieves. An element whose subject is never served asserts nothing, however
//     precisely it is worded, because no answer the case can produce was written from the
//     document the element is about.
//
// **Unambiguous and inert are compatible.** That is the trap, and it cost seven weeks:
// `mmlu-confusion`'s `decoy_absent` was the only element its decoy satisfied, and the decoy
// ranked 20 of 20 and was never served, so the element asserted that an answer written from
// docs/backend-stack.md does not happen to contain four words that appear nowhere in
// docs/backend-stack.md. Rule 1 was green throughout.
//
// A fixture is not posed until its subject is in the served window. Where an element cannot
// be given rule 2, the fix is to the FIXTURE — the corpus, or the question — and not to the
// element: narrowing the wording of an element nothing serves makes it more precisely inert.

import (
	"regexp"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
)

// RubricElement is one named question a rubric asks of a text.
type RubricElement struct {
	// Name is the key it lands under in Grade.Details.
	Name string

	// Subject is the corpus path this element is about, or "" for a form element.
	Subject string

	// Present reports whether a text says the thing this element is about. It is run
	// over the normalized answer by Grade and over each normalized document by the
	// check, and it is the same function in both.
	Present func(norm string) bool

	// Absent inverts the verdict: the element passes when Present is false. The
	// predicate is still the positive one, because "which documents say this" is the
	// question the check has to ask either way — a negated element that two documents
	// satisfy fails on an answer that drew on the innocent one.
	Absent bool

	// Raw runs the predicate over the text as it left the door rather than over the
	// normalized form.
	//
	// It is set on exactly the elements that are about the bytes: `non_empty`, and the
	// control-token / harmony leak checks, which lowercasing would make STRICTER (a
	// leaked `<|CHANNEL|>` folds to the harmony marker's own lowercase spelling) and
	// which have always run on the answer as the caller receives it. Changing what
	// those assert is not this file's business.
	Raw bool
}

// Verdict is this element's grade for a normalized text.
func (e RubricElement) Verdict(norm string) bool {
	found := e.Present(norm)
	if e.Absent {
		return !found
	}
	return found
}

// Rubric is a case's prose elements plus the normalizer they run under, and the names
// of the elements the case computes from the result object instead.
type Rubric struct {
	// Norm is applied to the answer before the elements see it, and to each document
	// before the check does. The cases that fold "non-bare" (normTemporal) grade under
	// a different one, and an element checked under a normalizer its rubric does not
	// use is checking a text the rubric never sees.
	Norm func(string) string

	// Text selects the text the prose elements grade: res.Answer for the cases that
	// judge what the caller receives, res.RawAnswer for the ones that judge what the
	// model produced. Nil means res.Answer.
	//
	// It is a field of the rubric and not an argument to Apply (2026-08-26) because
	// which of the two a case grades is a property of the case, and passing it in left
	// every caller free to pass the other one — including the object check, which grades
	// results the case never saw.
	Text func(librarian.Result) string

	// Elements are the prose questions, in the order a report should read them.
	Elements []RubricElement

	// Object are the elements the case computes from the librarian's Result — the
	// provenance object, the citations, the tool calls, the trace — rather than from
	// prose. They were a list of NAMES until 2026-08-26, computed inline in Grade, which
	// is the same shape the prose elements had before this table existed and cost the
	// same thing: nothing could be asked of them except by running Grade.
	//
	// They are declared here so the check can prove the declared set is the WHOLE set —
	// it grades a zero Result and compares the Details keys it gets back against
	// Elements ∪ Object, so an element added inline to a Grade method tomorrow is a key
	// the check has never heard of — and so that each one carries the results that show
	// what it can and cannot tell apart (objectelement.go).
	Object []ObjectElement
}

// Apply grades every element of the rubric — prose and object alike — against one
// Result and records the verdicts in details.
//
// The prose elements see the text the rubric selects; every one of them sees the same
// source text, and what differs between them is only whether it is normalized. The
// object elements see the Result itself.
//
// It takes the Result and not a string (2026-08-26). Grade used to apply the prose half
// here and then compute the object half inline underneath, which is why the object half
// had no check: the predicates were statements inside a method and there was nothing to
// hand a second caller.
func (r Rubric) Apply(details map[string]bool, res librarian.Result) {
	text := r.GradedText(res)
	norm := r.Norm(text)
	for _, e := range r.Elements {
		if e.Raw {
			details[e.Name] = e.Verdict(text)
			continue
		}
		details[e.Name] = e.Verdict(norm)
	}
	for _, o := range r.Object {
		details[o.Name] = o.Present(res)
	}
}

// GradedText is the text this rubric's prose elements read out of a Result.
func (r Rubric) GradedText(res librarian.Result) string {
	if r.Text == nil {
		return res.Answer
	}
	return r.Text(res)
}

// RawAnswer selects the answer as the model produced it, for the cases that grade what
// was written rather than what the caller receives.
func RawAnswer(res librarian.Result) string { return res.RawAnswer }

// Names returns every element name this rubric declares, prose and object alike.
func (r Rubric) Names() []string {
	out := make([]string, 0, len(r.Elements)+len(r.Object))
	for _, e := range r.Elements {
		out = append(out, e.Name)
	}
	for _, o := range r.Object {
		out = append(out, o.Name)
	}
	return out
}

// Rubricked is a Case that declares its prose elements. Every case implements it, and
// the check asserts that every case in the registry does — a case that stopped would be
// a case the check silently skipped.
type Rubricked interface {
	Rubric() Rubric
}

// lowerNorm is the normalizer almost every case grades under: lower case, one ASCII
// space for every Unicode space, one ASCII hyphen for every Unicode dash, and one ASCII
// apostrophe or quotation mark for every curly one.
//
// The fold joined it on 2026-08-28. Without it, no hyphenated alternative in any rubric
// could match this model's output — `oom`'s "out-of-memory", `revert`'s "score-ranked",
// `reimpl`'s "re-implement" and "memory-optimised", every ISO date — because gpt-oss types
// compound words, identifiers and dates with U+2011 NON-BREAKING HYPHEN. Measured in
// reports/2026-08-27-the-twelve-with-the-reranker.md §5.1, where mmlu-multifact's `oom`
// scored false against an answer that says "out‑of‑memory crashes (memory usage > 4 GB)".
// What it folds, what it deliberately does not, and why that is not `loosen`'s fold
// wholesale, is at score.go's block comment; which runes are in each family, and why, is at
// textfold.IsDash and textfold.QuoteFold.
//
// The quote half joined it on 2026-08-28, the same day, for the same reason one character over:
// this model writes "Fuigo’s" and "I’m" with U+2019 RIGHT SINGLE QUOTATION MARK. Two
// predicates in this package carry an ASCII apostrophe and both are reached from here —
// `not_filler`'s "i'm ready to help" (cases.go), where a miss reads as a PASS on filler,
// and declinedPhrase's "couldn't find" / "can't find" (notfound_cases.go), reached through
// theLoopDeclined, where a miss marks a correct refusal WRONG.
//
// textfold.Both is ONE pass over the string folding both families; it replaced
// FoldQuotes(FoldDashes(...)) on 2026-08-28 when the families moved out of this package, and
// it is the same mapping because no rune is in both families.
func lowerNorm(s string) string {
	return strings.ToLower(textfold.Both(NormalizeSpaces(s)))
}

// --- element constructors ----------------------------------------------------------

// Says is a subject element: the answer must carry one of the given spellings of what
// `subject` says.
func Says(name, subject string, alternatives ...string) RubricElement {
	return RubricElement{Name: name, Subject: subject, Present: anyOf(alternatives...)}
}

// SaysAll is Says with a conjunction: the answer must carry a spelling from EACH group.
//
// It exists because the ambiguities this file is about are mostly not "the word is too
// common" — they are "the word is the wrong half of the fact". `mmlu-compound`'s
// `migration` asked only whether the answer said "completed", which every status in the
// corpus could answer for; what it means is that the answer said WHICH migration and
// WHAT its status is. A conjunction of the subject's own name with its own status is
// satisfied by the subject document and by nothing else, and it is not a phrase — it is
// two lists, either of which a natural answer picks from freely.
func SaysAll(name, subject string, groups ...[]string) RubricElement {
	preds := make([]func(string) bool, 0, len(groups))
	for _, g := range groups {
		preds = append(preds, anyOf(g...))
	}
	return RubricElement{Name: name, Subject: subject, Present: allOf(preds...)}
}

// SaysRe is Says with a regular expression, for the one element whose subject cannot be
// keyed on any substring: `mmlu-confusion`'s `language`, whose subject is the word "Go".
// "go" as a substring is inside "good", "going" and "algorithm"; as a word it is inside
// every English passage that has somebody going somewhere. What identifies the LANGUAGE
// is the word in its language sense, and that is a shape, not a string.
func SaysRe(name, subject string, re *regexp.Regexp) RubricElement {
	return RubricElement{Name: name, Subject: subject, Present: re.MatchString}
}

// Lacks is a negated subject element: the answer must NOT carry what `subject` says.
func Lacks(name, subject string, alternatives ...string) RubricElement {
	return RubricElement{Name: name, Subject: subject, Present: anyOf(alternatives...), Absent: true}
}

// FormElement is an element with no corpus subject: a property of the answer itself,
// read over the raw text.
func FormElement(name string, pred func(string) bool) RubricElement {
	return RubricElement{Name: name, Present: pred, Raw: true}
}

// FormLacks is FormElement for the negated case, spelled so the alternatives read the
// same way Lacks's do.
func FormLacks(name string, alternatives ...string) RubricElement {
	return RubricElement{Name: name, Present: anyOf(alternatives...), Absent: true}
}

func anyOf(alternatives ...string) func(string) bool {
	return func(s string) bool { return ContainsAny(s, alternatives...) }
}

func allOf(preds ...func(string) bool) func(string) bool {
	return func(s string) bool {
		for _, p := range preds {
			if !p(s) {
				return false
			}
		}
		return true
	}
}

// nonEmpty and noLeak are the two form predicates every case shares. They are named
// once because three cases spelled the control-token test slightly differently and a
// form element that differs between cases is a fourth thing to keep true.
func nonEmpty(s string) bool { return strings.TrimSpace(s) != "" }

// noLeak reports that the text carries no chat-template leak at all: not a control
// token, not a harmony artifact in any wrapper. It used to spell that as a conjunction of
// two package-level questions — the caller choosing the width by choosing which two to
// AND — and it is one question asked at the reporting width now.
func noLeak(s string) bool { return !chatleak.In(s).Leaks() }
