package doctime

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"
)

// never is a record that places nothing: the lookup a caller supplies when there is no
// record behind it, or when the record has no entry for this document.
func never() (time.Time, bool) { return time.Time{}, false }

// at is a record that places a document at t.
func at(t time.Time) func() (time.Time, bool) {
	return func() (time.Time, bool) { return t, true }
}

var landing = time.Date(2026, 8, 19, 17, 4, 5, 0, time.UTC)

// TestTheNameIsReadInEveryFormTheRuleAccepts is step 1's whole behaviour, as a table.
//
// It is the union of the two tables the two former implementations were pinned by —
// pkg/librarian's TestFilenameDateForms and document's parity table — and every case
// is asserted against the value the rule produces rather than against a sibling
// implementation of it. That is the difference the move makes: there is no second
// implementation left to compare with, so the expectation is written down.
func TestTheNameIsReadInEveryFormTheRuleAccepts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNameIsReadInEveryFormTheRuleAccepts")()
	cases := []struct {
		name string
		path string
		want string
	}{
		// --- Accepted: leading separated (ISO extended + alt separators) ---
		{"leading extended", "reports/2026-07-22-note.md", "2026-07-22"},
		{"leading extended, no trailing slug", "reports/2026-07-22.md", "2026-07-22"},
		{"leading extended, bare (whole basename)", "2026-07-22", "2026-07-22"},
		{"leading underscore separator", "reports/2026_07_22-note.md", "2026-07-22"},
		{"leading underscore separator, underscore slug", "2026_08_15_notes.md", "2026-08-15"},
		{"leading dot separator", "reports/2026.07.22-note.md", "2026-07-22"},
		{"leading dot separator, dot slug", "2026.08.15.notes.md", "2026-08-15"},
		// --- Accepted: leading compact (ISO basic) ---
		{"leading compact, hyphen delim", "reports/20260722-note.md", "2026-07-22"},
		{"leading compact, underscore delim", "reports/20260722_note.md", "2026-07-22"},
		{"leading compact, whole basename", "20260722.md", "2026-07-22"},
		{"leading compact, letter boundary", "20260815x.md", "2026-08-15"},
		// --- Accepted: embedded hyphenated ---
		{"embedded hyphenated after prefix", "reports/report-2026-07-22-foo.md", "2026-07-22"},
		{"embedded hyphenated at end", "reports/notes-2026-07-22.md", "2026-07-22"},
		{"embedded hyphenated after a letter", "x2026-08-15.md", "2026-08-15"},
		// --- Precedence: leading anchor wins over a later date ---
		{"leading beats embedded", "reports/2026-07-22-supersedes-2020-01-01.md", "2026-07-22"},
		// --- Precedence: the first PLAUSIBLE embedded date wins ---
		{"implausible embedded is passed over", "a-1111-11-11-b-2026-08-15.md", "2026-08-15"},

		// --- Rejected: mixed separators are not a leading separated date, and the
		// '_' keeps the embedded (hyphen-only) scan from reading it ---
		{"mixed separators", "2026-08_15.md", ""},
		// --- Rejected: out-of-range (plausibility) -> step 2's cue ---
		{"leading extended, month 77", "reports/2026-77-99-note.md", ""},
		{"leading extended, month 13", "reports/2026-13-01-note.md", ""},
		{"leading extended, day 32", "reports/2026-07-32-note.md", ""},
		{"leading extended, day 00", "reports/2026-07-00-note.md", ""},
		{"compact, month 56 (a plain 8-digit id)", "reports/12345678-note.md", ""},
		{"compact, month 13", "reports/20261301-note.md", ""},
		{"compact, day 32", "reports/20260732-note.md", ""},
		{"compact, year below range", "reports/18991231-note.md", ""},
		// --- Rejected: boundary (a longer digit run is not truncated) ---
		{"nine digits, not an 8-digit date", "reports/123456789-note.md", ""},
		{"ten digits after the day", "2026-08-155.md", ""},
		{"a digit before the year blocks the embedded scan", "42026-08-15.md", ""},
		// --- Rejected: embedded compact / embedded alt-separator (ambiguous) ---
		{"embedded compact not scanned", "reports/report-20260722-foo.md", ""},
		{"leading compact blocked by non-digit prefix", "reports/v20260722-note.md", ""},
		{"embedded underscore not scanned", "reports/report-2026_07_22-foo.md", ""},
		// --- Rejected: locale-ambiguous / non-ISO forms ---
		{"day-first DD-MM-YYYY", "reports/22-07-2026-note.md", ""},
		{"two-digit year", "reports/26-07-22-note.md", ""},
		{"month name", "reports/2026-jul-22-note.md", ""},
		{"non-zero-padded", "reports/2026-7-5-note.md", ""},
		// --- Plausibility bounds, both edges, both sides ---
		{"lower bound accepted", "1900-01-01-x.md", "1900-01-01"},
		{"below the lower bound", "1899-12-31.md", ""},
		{"upper bound accepted", "2999-12-31.md", "2999-12-31"},
		{"above the upper bound", "3000-01-01.md", ""},
		// --- The BASENAME is what is read ---
		{"a dated basename under any directory", "dir/2026-08-15-x.md", "2026-08-15"},
		{"a dated directory does not date the file", "2026-08-15-dir/notes.md", ""},
		// --- Rejected: no date at all ---
		{"no date", "reports/journal.md", ""},
		{"version token, not a date", "reports/release-v1.2.3-notes.md", ""},
		{"short", "a.md", ""},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Parse(tc.path)
			if got != tc.want {
				t.Errorf("Parse(%q) = %q, want %q", tc.path, got, tc.want)
			}
			if ok != (tc.want != "") {
				t.Errorf("Parse(%q) ok = %v, want %v: ok must be exactly 'the rule produced a label'", tc.path, ok, tc.want != "")
			}
		})
	}
}

// TestTheNameAnswersFirstAndForFree is step 1's primacy, and the "for free" half is
// what makes it worth a test: the record's lookup is not called at all.
func TestTheNameAnswersFirstAndForFree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNameAnswersFirstAndForFree")()
	reads := 0
	when := Of("2026-08-19", true, FromTheName, func() (time.Time, bool) {
		reads++
		return landing, true
	})
	if reads != 0 {
		t.Fatalf("the record was read %d times for a document its name places", reads)
	}
	day, ok := when.Named()
	if !ok || day != "2026-08-19" {
		t.Fatalf("Named() = %q, %v; want the name's day", day, ok)
	}
	if _, ok := when.Landed(); ok {
		t.Fatal("Landed() answered for a document the NAME placed: the two facts are not interchangeable")
	}
	if !when.Placed() {
		t.Fatal("a document the name placed is placed")
	}
}

// TestTheRecordAnswersWhenTheNameCannot covers both of step 2's conditions — a name
// with no date, and a caller that has already found a day is not enough.
func TestTheRecordAnswersWhenTheNameCannot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecordAnswersWhenTheNameCannot")()
	for _, tc := range []struct {
		name  string
		day   string
		named bool
		depth Depth
	}{
		{"the name carries no date", "", false, FromTheName},
		{"the day did not decide, so the caller asked for the instant", "2026-08-19", true, ToTheInstant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			when := Of(tc.day, tc.named, tc.depth, at(landing))
			got, ok := when.Landed()
			if !ok || !got.Equal(landing) {
				t.Fatalf("Landed() = %v, %v; want the record's instant", got, ok)
			}
			if _, ok := when.Named(); ok {
				t.Fatal("Named() answered for a document the RECORD placed")
			}
		})
	}
}

// TestTheNameIsWhatIsLeftWhenTheRecordCannotPlaceIt: a dated document whose commit has
// not landed (or whose record was lost) is still placed — by its name. This is the
// case an "ask the record when the day is not enough" rule would drop if it forgot the
// fallback, which is why the fallback is inside the rule and not at the callers.
func TestTheNameIsWhatIsLeftWhenTheRecordCannotPlaceIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNameIsWhatIsLeftWhenTheRecordCannotPlaceIt")()
	when := Of("2026-08-19", true, ToTheInstant, never)
	day, ok := when.Named()
	if !ok || day != "2026-08-19" {
		t.Fatalf("Named() = %q, %v; want the name's day back", day, ok)
	}
}

// TestPlacedByNeitherIsAnAnswer is the third state: no date in the name, nothing in
// the record. The zero Time, and it is reached only after both steps have run.
func TestPlacedByNeitherIsAnAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPlacedByNeitherIsAnAnswer")()
	when := Of("", false, FromTheName, never)
	if when.Placed() {
		t.Fatal("a document neither step could place must not report itself placed")
	}
	if _, ok := when.Named(); ok {
		t.Fatal("Named() answered")
	}
	if _, ok := when.Landed(); ok {
		t.Fatal("Landed() answered")
	}
	if when != (Time{}) {
		t.Fatalf("the unplaced answer must BE the zero value, got %+v", when)
	}
}

// TestTheRecordIsAskedAtMostOnce bounds what the rule costs: one call, whatever the
// outcome. A caller that memoises gets "resolved once per document" from this; a
// caller that does not still never pays twice for one derivation.
func TestTheRecordIsAskedAtMostOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecordIsAskedAtMostOnce")()
	for _, tc := range []struct {
		name   string
		day    string
		named  bool
		depth  Depth
		landed func() (time.Time, bool)
	}{
		{"unnamed, record hits", "", false, FromTheName, at(landing)},
		{"unnamed, record misses", "", false, FromTheName, never},
		{"named, instant asked for, record hits", "2026-08-19", true, ToTheInstant, at(landing)},
		{"named, instant asked for, record misses", "2026-08-19", true, ToTheInstant, never},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			counted := func() (time.Time, bool) { reads++; return tc.landed() }
			Of(tc.day, tc.named, tc.depth, counted)
			if reads != 1 {
				t.Fatalf("the record was read %d times, want exactly 1", reads)
			}
		})
	}
}

// TestTheRuleImportsNothingButTheStandardLibrary is the placement's own condition,
// held mechanically rather than by the package comment saying so.
//
// The rule is vocabulary: it is reached from a published client stack (pkg/librarian)
// and from the store's ordering key (internal/storage) alike, so anything it imported
// would become a dependency of both. A third-party import here is a defect in the
// placement, not in the import.
func TestTheRuleImportsNothingButTheStandardLibrary(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRuleImportsNothingButTheStandardLibrary")()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if perr != nil {
			t.Fatal(perr)
		}
		scanned++
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			// A standard-library path's first element has no dot in it; every
			// module path's does (a domain).
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				t.Errorf("%s imports %q; the rule imports nothing but the standard library", name, path)
			}
		}
	}
	if scanned < 1 {
		t.Fatal("no production sources scanned; the walker is broken")
	}
}
