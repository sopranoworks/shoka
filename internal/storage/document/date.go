package document

import (
	"fmt"
	"strconv"
	"strings"
)

// The filename-date parse, NewFileRef's own machinery. Everything in this file is
// unexported and basenameDate's one caller is NewFileRef (a test pins both
// mechanically): one place parses, everything else reads the FileRef.
//
// # This is a second implementation of pkg/librarian's rule, on purpose
//
// The rule these functions implement IS pkg/librarian's filenameDate
// (pkg/librarian/corpus.go:101-137 and its helpers), duplicated here rule for rule —
// the resolution order, the boundary conditions, the 1900-2999 plausibility bounds,
// the normalized output. Sharing one implementation is not available across the
// boundary: filenameDate is unexported inside the published pkg/librarian module,
// exporting it would widen a published API for an internal consumer, pkg must never
// import the root module, and this package's charter (chunk.go) caps its imports at
// pkg/vector and the standard library — the librarian is an LLM client stack, not
// vocabulary. What keeps the copies from drifting is a parity assertion, not care:
// TestFileRefDateMatchesTheLibrariansRule compares this parse against DateLabel's
// output over every shape the rule distinguishes, so a divergence fails a test.

// Date-plausibility bounds for a filename date label: a sane document-era year and
// in-range month/day. The year bound is the real safety lever for the compact form
// (a bare 8-digit run) — it trims most non-date digit runs; month/day do the rest.
// Same values as pkg/librarian's dateMinYear/dateMaxYear, asserted by the parity
// table like every other part of the rule.
const (
	dateMinYear = 1900
	dateMaxYear = 2999
)

// basenameDate extracts a normalized YYYY-MM-DD date written into the basename of
// path, or ok=false if the basename carries no parseable date.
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
// Every accepted form is validated for plausibility (dateMinYear..dateMaxYear,
// month 01-12, day 01-31), so a non-date digit run (12345678-, an out-of-range
// 2026-77-99) is rejected and the basename is answered dateless.
func basenameDate(path string) (string, bool) {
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
