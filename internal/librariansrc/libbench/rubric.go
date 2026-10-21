package libbench

// A rubric's prose elements, declared as data.
//
// # What this is for
//
// Every case grades an answer by asking a handful of substring questions of its text:
// does it give the date, does it name the tool, does it carry the decoy's words. A
// question written inline in a Grade method cannot be asked of anything except an
// answer — in particular not of the CORPUS, where a coincidence hides: `mmlu-multifact`
// graded on the substring "updated" for `reimpl` and "july 7" for `reimpl_date` would be
// satisfied by status/vector-rebuild.md — an unrelated document the same question
// retrieves, inside the read window — which says "the updated nomic-embed-text-v1.5
// embedding model" and "in progress as of July 7, 2026". An answer that never accounted
// for the re-implementation could then be graded Correct on that coincidence.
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
// **Unambiguous and inert are compatible.** That is the trap: where an element such as
// `mmlu-confusion`'s `decoy_absent` is the only one its decoy satisfies, and the decoy
// ranks 20 of 20 and is never served, the element asserts that an answer written from
// docs/backend-stack.md does not happen to contain four words that appear nowhere in
// docs/backend-stack.md. Rule 1 stays green throughout.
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

	// IgnoreQuoted runs a negated element over the answer WITHOUT the spans it puts in double
	// quotes. A document's own words, quoted and attributed, are the document speaking and not
	// the answer asserting - the element's comment says history "quoted" is allowed, and a
	// plain substring test cannot tell (an answer that opens "Current state: bare"
	// and then quotes the stale report's sentence as the conflicting source would fail
	// `not_stale_current` for quoting it).
	IgnoreQuoted bool
	// IgnoreAttributed runs a negated element over the answer WITHOUT the clause an attribution
	// verb opens ("<the report> says Thicket currently uses non-bare ..." to the end of its
	// sentence): that clause is the source's claim reported, which is what an answer that
	// discloses a conflict between documents does, and it is not the answer asserting it
	// (an answer may open "Current state: bare" and then report the older
	// document's claim in its own words, with no quotation marks).
	// The same elements as IgnoreQuoted, for the same reason; an assertion outside such a clause
	// still fails.
	IgnoreAttributed bool

	// Tuned declares that this element's PASS depends on how a particular model spells,
	// formats, scores or embeds — and which property of that model's role it is one test
	// of. The zero value is the general case.
	//
	// # Why it is on the element and not on the case
	//
	// Because an element is the unit that carries a spelling. `synthesis-6doc` grades
	// `non_empty` and `stripped_clean` and `not_filler` under one rubric: the first is
	// true of any model that answers at all, the second is one chat template's syntax,
	// and the third is a list of greetings that were observed rather than derived. A
	// declaration on the case would say one thing about three different questions, which
	// is the collapse this field exists to undo.
	//
	// # An element can be BOTH, and the field says which half is which
	//
	// `no_control_leak` asserts that no control token reaches a caller — general, and true
	// of every model — using patterns that are one template's — tuned. What is declared
	// here is the PROPERTY (which carries over to another model) beside the ROLE (which
	// says whose spellings the pattern is). The assertion is not weakened by the
	// declaration; nothing about what any element asks changed when this field was added.
	//
	// # It carries no model name
	//
	// Which model the role is calibrated against comes from the registry, which reads it
	// from a file (calibration.go).
	Tuned Calibration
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
	// It is a field of the rubric and not an argument to Apply because
	// which of the two a case grades is a property of the case, and passing it in would leave
	// every caller free to pass the other one — including the object check, which grades
	// results the case never saw.
	Text func(librarian.Result) string

	// Elements are the prose questions, in the order a report should read them.
	Elements []RubricElement

	// Object are the elements the case computes from the librarian's Result — the
	// provenance object, the citations, the tool calls, the trace — rather than from
	// prose. As a list of NAMES computed inline in Grade, nothing could be asked of them
	// except by running Grade.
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
// It takes the Result and not a string, so that the object half is applied here with the
// prose half. Computed inline in a Grade method, the object predicates would be statements
// with nothing to hand a second caller, and so could not be checked.
func (r Rubric) Apply(details map[string]bool, res librarian.Result) {
	text := r.GradedText(res)
	norm := r.Norm(text)
	prose := withoutCitations(norm, res, r.Norm)
	for _, e := range r.Elements {
		if e.Raw {
			details[e.Name] = e.Verdict(text)
			continue
		}
		if e.IgnoreQuoted || e.IgnoreAttributed {
			read := prose
			if e.IgnoreQuoted {
				read = withoutQuotedSpans(read)
			}
			if e.IgnoreAttributed {
				read = withoutAttributedClauses(read)
			}
			details[e.Name] = e.Verdict(read)
			continue
		}
		details[e.Name] = e.Verdict(prose)
	}
	for _, o := range r.Object {
		details[o.Name] = o.Present(res)
	}
}

// withoutCitations removes, from an already-normalized text, the normalized form of the path of
// every document the run handed the answering model.
//
// # The rule: an element's subject must be exhibited by the ANSWER, not by a file name
//
// A subject element asks whether the answer SAID something. A path is not something the
// answer said - it is a name the corpus supplied, and the words inside it are the corpus's
// words. `mmlu-recall`'s `tool` asks for "fuigo", which the citation
// `changelog/2026-07-03-fuigo-install.md` would satisfy on an answer whose prose says
// "the build tool" and never writes the word. The answering model cites by marker and
// is told not to write paths, but what it writes in its prose is untouched, file names
// included, and an element must still not be satisfied by one.
//
// The paths removed are the run's own table (Provenance.HandedPaths): every document the model
// was handed. Nothing here finds a path in the prose by its shape, so there is no second notion
// of what a path is to keep in step with the machine's.
//
// # Why it is removed AFTER normalizing, on both sides
//
// The needle is folded with the normalizer that produced the haystack, which is
// `textfold.Loose`'s discipline and for the same reason: a model writing a fancy hyphen in
// `2026-07-03` has written the path, and a literal comparison would miss it and leave the
// words inside it readable.
//
// # What it does NOT remove
//
// A bare word that happens to name a document. "recorded in the project's README on July 3,
// 2026" keeps its "README", because that one is prose: the model said it. Only a handed path
// goes. Raw elements are untouched, because they are about the bytes as they left the door.
func withoutCitations(norm string, res librarian.Result, normalize func(string) string) string {
	drop := func(s string) {
		s = strings.TrimSpace(normalize(s))
		if s == "" {
			return
		}
		norm = strings.ReplaceAll(norm, s, " ")
	}
	for _, p := range res.Provenance.HandedPaths() {
		drop(p)
	}
	return norm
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

// lowerNorm is the normalizer almost every case grades under: textfold.Lower, taken as a
// string.
//
// What it folds, and why, is at textfold.Lower; which runes are in each family, and why, is
// at textfold's isDash and quoteFold. The composition — ToLower over a fold over a space
// fold — lives there and is not hand-rolled by each caller: a caller that has to remember
// three steps is a caller that forgets one.
//
// # The seam this does NOT close, named rather than left to a diff
//
// It hands back a STRING, because `Rubric.Norm` is `func(string) string` and
// `RubricElement.Present` is `func(norm string) bool`, so an element's alternatives are
// compared against it by `strings.Contains` at a call site the fold cannot reach. Making
// that seam type-safe means `Present` taking a `textfold.Norm`, which means splitting the
// signature — `Raw` elements are handed the answer itself, not a normalized form — and
// rewriting every element constructor and every case file with it. That is a larger change
// than a normalizer fix warrants.
//
// What stands in for it is TestEveryRubricAlternativeIsAlreadyFolded: an alternative the
// fold would CHANGE is an alternative that can never match a folded answer, and that is
// checkable over the whole registry without touching a signature.
func lowerNorm(s string) string { return textfold.Lower(s).String() }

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

// TunedTo marks an element as calibrated against a model role, and returns it.
//
// It is a decorator over the existing constructors rather than a parameter on each of
// them, for one reason: a parameter would have to be passed by the ninety-odd GENERAL
// elements too, as a zero value nobody reads, and a field everybody has to write is a
// field somebody fills in wrongly. Declaring the exception keeps the general case
// unwritten, which is what it is.
//
// It changes NOTHING about what the element asks — not its predicate, not its subject, not
// its alternatives, not whether it is raw or negated. The check that says so is
// TestTheDeclarationChangesNoElementsVerdict.
func TunedTo(e RubricElement, role Role, property string) RubricElement {
	e.Tuned = Calibration{Role: role, Property: property}
	return e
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

// attributedClause is an attribution verb and what follows it to the end of the sentence
// (a full stop before a space or the end, a semicolon, a line break, or a word that turns the
// sentence back on the answer's own voice: but, however, although, whereas, while, yet). The verbs are the ones that report
// what a source holds; none of them is a verb the answer uses of itself.
var attributedClause = regexp.MustCompile(`\b(?:says|said|states|stated|reports|reported|describes|described|calls|called|records|recorded|claims|claimed|notes|noted|confirms|confirmed)\b[^\n]*?(?:\.(?:\s|$)|;|\s(?:but|however|although|whereas|while|yet)\s|\n|$)`)

// withoutAttributedClauses blanks every attributed clause.
func withoutAttributedClauses(s string) string { return attributedClause.ReplaceAllString(s, " ") }

// withoutQuotedSpans removes every span in double quotes (straight or typographic), and an
// unclosed opening quote with everything after it is left in place: a quote that never closes is
// not known to be a quotation.
func withoutQuotedSpans(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		var closer rune
		switch r {
		case '"':
			closer = '"'
		case '\u201c':
			closer = '\u201d'
		}
		if closer == 0 {
			b.WriteRune(r)
			continue
		}
		end := -1
		for j := i + 1; j < len(rs); j++ {
			if rs[j] == closer {
				end = j
				break
			}
		}
		if end < 0 {
			b.WriteRune(r)
			continue
		}
		b.WriteRune(' ')
		i = end
	}
	return b.String()
}
