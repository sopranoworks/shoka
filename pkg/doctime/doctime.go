// Package doctime decides WHEN a document is.
//
// One rule, two steps, and the order of them is the whole point:
//
//  1. THE DATE WRITTEN INTO ITS NAME, when the name carries one. This is what a
//     reader means by a document's date — a document ABOUT the 3rd, ingested on the
//     20th, is the 3rd's — and it is free: pure string work over a basename, done
//     once, with no read, no transaction and no walk.
//  2. THE INSTANT ITS COMMIT LANDED, when and only when the name cannot answer:
//     either the name carries no date at all, or two documents carry the SAME DAY and
//     something still has to order them. A name's date has no time of day, so it
//     cannot say which of two same-day documents came first; a commit can, to the
//     second.
//
// And when neither can place it, that is an ANSWER — the third state — not a missing
// value. What a caller does with it (an order, a label, a range bound) is the
// caller's; that this is the state, and that it is reached only after both steps have
// failed, is this package's.
//
// # Why it is here, and not in either caller
//
// Two callers ask this question. The search orders documents by it and bounds a date
// range with it (internal/storage/recency.go); the librarian shows it beside a hit and
// orders its recency slot by it (pkg/librarian). Each used to derive it with its own
// code — the same two facts, the same order, the same fallback, written twice, kept in
// step by a parity test that could only say the two agreed on the cases it happened to
// list. A parity test is not a shared rule: it states an agreement, it does not make
// one.
//
// The rule needs two things and neither caller's package is where both live: a
// document's NAME, and a way to obtain the instant its commit landed. Neither is
// storage's and neither is the librarian's — a name is a string, and the record is
// reached through a function the caller supplies, because WHERE the instant is kept
// and what may be paid to read it are the caller's business and the only things the
// two are allowed to differ about. So the rule sits in the one place both can reach:
// pkg, beside the other vocabulary both sides already share (pkg/vector).
//
// It is in pkg/ and not internal/ for a reason that is not convenience: pkg/librarian
// is a published module that must never import the root module, so a rule the
// librarian derives cannot live under internal/. The alternative to moving it is
// keeping two copies, which is what this replaces.
//
// # It imports nothing but the standard library
//
// Deliberately, and it is checked (TestTheRuleImportsNothingButTheStandardLibrary).
// The rule is vocabulary: it must be reachable from a published client stack and from
// the store's ordering key alike, so anything it imported would become a dependency of
// both.
//
// # What it does NOT do
//
// It does not read the record (the caller's function does), it does not store an
// instant, it does not order two documents against each other, and it does not turn
// its answer into a key or a label. Those are what the callers do with it, and they
// differ — which is exactly why they are outside.
package doctime

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Depth is how far a caller needs the rule to go, and there are exactly two answers.
//
// It is not an optimisation switch. It is the second half of step 2's condition —
// "when the name cannot answer" — made explicit at the call site, because only the
// caller knows whether a DAY is enough for what it is about to do. A key that will be
// compared with other keys is fine with a day; a comparison that has just found two
// days equal is not.
type Depth int

const (
	// FromTheName is step 1: the name's day when the name carries one, and step 2
	// only when it does not. This is what a write, a walk and a displayed label ask
	// for, and it is why most documents in a dated corpus cost no record read at all.
	FromTheName Depth = iota
	// ToTheInstant is step 2 asked for outright: the name's day has already failed
	// to decide something, so the record is read. Only a tie-break asks for this,
	// and only after two days have compared equal.
	ToTheInstant
)

// placement is which step placed a document. It is unexported because a caller does
// not branch on a number: it asks Named and Landed, each of which answers with its own
// value and its own discriminant, and at most one of them says yes.
type placement uint8

const (
	unplaced placement = iota
	byName
	byRecord
)

// Time is the rule's answer, and it has exactly three states:
//
//   - PLACED BY THE NAME — Named answers a YYYY-MM-DD day, Landed does not answer;
//   - PLACED BY THE RECORD — Landed answers an instant, Named does not answer;
//   - PLACED BY NEITHER — the zero value; neither answers.
//
// The two accessors are never both true. They are two accessors and not one because
// they are different facts on different scales: a day the document CALLS itself, with
// no time of day, and the instant its commit landed, to the second. A caller that
// wanted one must never be handed the other, and a caller that needs to know which it
// got asks the one it can use.
//
// The zero value is the third state and not an unexamined one: Of returns it only
// after both steps have run and neither answered.
type Time struct {
	by     placement
	day    string
	landed time.Time
}

// Named is the day written into the document's name, when that is what placed it.
// ok=false means the name did NOT place this document — either it carries no date, or
// the record answered instead and its instant is the finer fact.
func (t Time) Named() (day string, ok bool) {
	if t.by != byName {
		return "", false
	}
	return t.day, true
}

// Landed is the instant the document's commit landed, when that is what placed it.
// ok=false means the record did not place it: the name answered first, or nothing did.
func (t Time) Landed() (at time.Time, ok bool) {
	if t.by != byRecord {
		return time.Time{}, false
	}
	return t.landed, true
}

// Placed reports whether either step placed the document — the negation of the third
// state, spelled so a caller and a test can say it plainly.
func (t Time) Placed() bool { return t.by != unplaced }

// Of is THE RULE. Every caller calls this; no caller implements a step of it.
//
// `day` and `named` are step 1's answer — what Parse said about the document's name.
// They are passed IN rather than parsed here because the parse is done once, where the
// name is first seen (document.NewFileRef does it at construction, and re-parsing it
// per comparison is the cost that made this rule worth writing down), and because the
// answer is a value: a caller cannot make step 1 mean something else by passing it,
// only mis-state what its own name said.
//
// `landed` is how the record reaches the rule, and it is a function because the rule
// decides WHEN the record is consulted and the caller decides HOW. It is called at
// most once, and it is not called at all when step 1 answers — which is the whole of
// what makes a dated corpus cost nothing here. A caller that memoises it (see
// document.FileRef.Resolve) gets "resolved once per document" for free; a caller whose
// record is already in hand (see librarian.Hit.Modified) returns it.
//
// The fallback, the order of the steps and the absent case are all inside this
// function. That is the point of it: none of the three is left to a caller to
// remember.
func Of(day string, named bool, d Depth, landed func() (time.Time, bool)) Time {
	if named && d == FromTheName {
		// Step 1 answers, and it answers for free.
		return Time{by: byName, day: day}
	}
	// Step 2. Either the name is silent, or the caller has already found that a day
	// is not enough.
	if t, found := landed(); found {
		return Time{by: byRecord, landed: t}
	}
	if named {
		// The record cannot answer either — the commit has not landed, or the
		// record was lost. The name is what is left, and it is a real answer: this
		// document says which day it is about.
		return Time{by: byName, day: day}
	}
	// Nothing names a time for this document. That is the third state, and it is a
	// position a caller can act on, not a value that went missing.
	return Time{}
}

// Date-plausibility bounds for a date written into a name: a sane document-era year
// and in-range month/day. The year bound is the real safety lever for the compact form
// (a bare 8-digit run) — it trims most non-date digit runs; month/day do the rest.
const (
	dateMinYear = 1900
	dateMaxYear = 2999
)

// Parse is STEP 1: the normalized YYYY-MM-DD date written into the basename of path,
// or ok=false when the basename carries no parseable date. It reads the date forms a
// general-purpose document system should read, judged on parse-safety rather than on
// any one operator's naming convention.
//
// Resolution order — a LEADING anchor takes precedence, then a bounded embedded date:
//  1. Leading separated  YYYY<sep>MM<sep>DD  with sep the same char in {- _ .}
//     (ISO 8601 extended is the '-' case; '_'/'.' are the alt-separator forms).
//  2. Leading compact     YYYYMMDD           (ISO 8601 basic), digit-bounded.
//  3. The first bounded hyphenated  YYYY-MM-DD  occurring later in the basename
//     (e.g. report-2026-07-22-foo.md). Only the self-identifying hyphenated form is
//     scanned non-leading; an embedded compact 8-digit run or _/. group is far more
//     likely a non-date token (id, hash, version) than a date, so those are not.
//
// Every accepted form is validated for plausibility (dateMinYear..dateMaxYear, month
// 01-12, day 01-31), so a non-date digit run (12345678-, an out-of-range 2026-77-99)
// is rejected and the name is answered dateless — which is step 2's cue, not an error.
//
// Pure string work: no clock, no store, no allocation beyond the normalized label.
func Parse(path string) (day string, ok bool) {
	base := path
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if d, ok := leadingSeparatedDate(base); ok {
		return d, true
	}
	if d, ok := leadingCompactDate(base); ok {
		return d, true
	}
	if d, ok := embeddedHyphenatedDate(base); ok {
		return d, true
	}
	return "", false
}

// leadingSeparatedDate parses a leading YYYY<sep>MM<sep>DD where sep is the SAME
// character at both positions and one of {- _ .}. Requires zero-padded fields, a
// right boundary (non-digit or end) after the day so a longer run is not misread,
// and a plausible date. Normalizes the separator to '-'.
func leadingSeparatedDate(base string) (string, bool) {
	if len(base) < 10 {
		return "", false
	}
	sep := base[4]
	if !isDateSep(sep) || base[7] != sep {
		return "", false
	}
	if !allDigits(base[0:4]) || !allDigits(base[5:7]) || !allDigits(base[8:10]) {
		return "", false
	}
	if !rightBoundary(base, 10) {
		return "", false
	}
	return normalizedDate(base[0:4], base[5:7], base[8:10])
}

// leadingCompactDate parses a leading YYYYMMDD (ISO 8601 basic): exactly 8 leading
// digits with a right boundary (non-digit or end) — so 123456789- is not truncated
// to an 8-digit "date" — and a plausible date. This form has the most
// false-positive exposure (a bare digit run), so the plausibility check is what
// makes it safe.
func leadingCompactDate(base string) (string, bool) {
	if len(base) < 8 || !allDigits(base[0:8]) {
		return "", false
	}
	if !rightBoundary(base, 8) {
		return "", false
	}
	return normalizedDate(base[0:4], base[4:6], base[6:8])
}

// embeddedHyphenatedDate scans for the first bounded YYYY-MM-DD (hyphenated ISO
// extended only) occurring within base — e.g. report-2026-07-22-foo.md. Both sides
// must be non-digit boundaries so an adjacent digit cannot shift a field, and the
// date must be plausible. Deliberately restricted to the hyphenated form: an
// embedded compact run or _/. group is too ambiguous to read mid-name.
func embeddedHyphenatedDate(base string) (string, bool) {
	for i := 0; i+10 <= len(base); i++ {
		if i > 0 && isDigit(base[i-1]) {
			continue // left boundary: year must not be preceded by a digit
		}
		if base[i+4] != '-' || base[i+7] != '-' {
			continue
		}
		if !allDigits(base[i:i+4]) || !allDigits(base[i+5:i+7]) || !allDigits(base[i+8:i+10]) {
			continue
		}
		if !rightBoundary(base, i+10) {
			continue
		}
		if d, ok := normalizedDate(base[i:i+4], base[i+5:i+7], base[i+8:i+10]); ok {
			return d, true
		}
	}
	return "", false
}

// normalizedDate validates the (already all-digit) year/month/day fields against
// the plausibility bounds and returns the canonical YYYY-MM-DD string, or ok=false
// if the date is out of range.
func normalizedDate(yStr, mStr, dStr string) (string, bool) {
	y, _ := strconv.Atoi(yStr)
	m, _ := strconv.Atoi(mStr)
	d, _ := strconv.Atoi(dStr)
	if y < dateMinYear || y > dateMaxYear || m < 1 || m > 12 || d < 1 || d > 31 {
		return "", false
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, m, d), true
}

func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isDateSep(c byte) bool { return c == '-' || c == '_' || c == '.' }

// allDigits reports whether s is non-empty and every byte is an ASCII digit.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

// rightBoundary reports whether index i is a right edge for a date token: the end of
// s or a non-digit, so a longer digit run is never truncated into a spurious date.
func rightBoundary(s string, i int) bool { return i >= len(s) || !isDigit(s[i]) }
