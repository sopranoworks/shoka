package search

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// ErrDateRange is a date that is not a date, or a range whose ends are the wrong way
// round. It is refused at the door, like every other member of the field: a stage
// downstream must never be handed a bound nothing validated.
var ErrDateRange = errors.New("search: from/to must be YYYY-MM-DD, with from no later than to")

// Within is WHICH PART OF THE CORPUS is being looked at: the range of dates a
// document's own name may carry for the question to be asked of it.
//
// # It belongs to the field, not to the question
//
// A date range says nothing about what is being asked. It says which documents the
// asking is over — the same statement `searchIn` and `mode` make — so it is a member of
// CTX, it is fixed when the field opens, and a narrowed search is a DIFFERENT FIELD
// whose candidates never meet an unnarrowed one's (sameField).
//
// # Both ends are always dates once it is set
//
// An absent end is not a sentinel and not a special case downstream: it is filled, at
// the door, with the corresponding end of what a filename date can BE
// (document.DateBounds). So a set range is always a closed interval of labels, every
// consumer compares two dates rather than branching on absence, and the ONE place that
// knows how open an open end is is this constructor.
//
// # The zero value is the whole corpus
//
// Not "an empty range that holds nothing" — the absent range, which is what a question
// asked of everything opens with. Holds answers true for every document on it, and a
// walk given it is bounded by nothing.
//
// # It is comparable
//
// Two strings, so `a == b` is the whole of "the same part of the corpus", which is what
// the field's identity comparison needs.
type Within struct {
	// from and to are normalized YYYY-MM-DD labels, or both empty for the whole
	// corpus. There is no third state: ParseWithin fills an open end.
	from, to string
}

// ParseWithin is the one place a request's two strings become the field's range.
//
// Two empty strings are the whole corpus — the ordinary case, and not an error. Anything
// else must be a plausible YYYY-MM-DD label on the end that is present, and the present
// ends must not cross. An unparseable or crossed range is REFUSED rather than ignored: a
// caller that mistyped a date and got the whole corpus back would be told nothing, and
// the answer it read would be an answer to a different question.
func ParseWithin(from, to string) (Within, error) {
	if from == "" && to == "" {
		return Within{}, nil
	}
	earliest, latest := document.DateBounds()
	if from == "" {
		from = earliest
	}
	if to == "" {
		to = latest
	}
	if !plausibleDate(from) {
		return Within{}, fmt.Errorf("%w: from=%q", ErrDateRange, from)
	}
	if !plausibleDate(to) {
		return Within{}, fmt.Errorf("%w: to=%q", ErrDateRange, to)
	}
	if from > to {
		return Within{}, fmt.Errorf("%w: from=%q to=%q", ErrDateRange, from, to)
	}
	return Within{from: from, to: to}, nil
}

// Set reports whether a range was asked for at all. The zero Within is the whole
// corpus, and a walk given it narrows nothing.
func (w Within) Set() bool { return w.from != "" }

// From and To are the range's ends as normalized labels. On an unset range both are
// empty, which is the one state that has no ends rather than a pair of sentinels.
func (w Within) From() string { return w.from }
func (w Within) To() string   { return w.to }

// String is what a log line and a field identity spell. An unset range is "" so that
// two unnarrowed searches read as what they are.
func (w Within) String() string {
	if !w.Set() {
		return ""
	}
	return w.from + ".." + w.to
}

// Holds reports whether a document whose name carries `date` (or carries none, dated =
// false) is inside the range.
//
// # A document with no date is inside no range
//
// This is a DECISION and it is the whole of the rule for such a document. A range asks
// for the documents of a period; a document that names no period is not known to be in
// one, and admitting it would put a document nothing dated into an answer the reader
// narrowed precisely to exclude what it could not place. The alternative — treating
// dateless as "always inside" — makes a narrowed search unable to narrow, because the
// dateless documents of a corpus are exactly the ones a date cannot separate.
//
// It agrees with where such a document already sits: 5502afb put it LAST in every
// term's postings, after every dated one, and the key it sits at is outside the key
// range any date maps to. So the walk never reaches it, and this statement and that
// walk are the same statement.
func (w Within) Holds(date string, dated bool) bool {
	if !w.Set() {
		return true
	}
	if !dated {
		return false
	}
	return date >= w.from && date <= w.to
}

// HoldsFile is Holds, asked of the one thing that parses a date out of a name. It is
// here so that no consumer has to remember to ask for the pair.
func (w Within) HoldsFile(f *document.FileRef) bool {
	return w.Holds(f.Date())
}

// plausibleDate is the label check, and it is only a check: the parse that DECIDES what
// a date is lives in document (basenameDate, one implementation, one caller). This
// validates the shape a caller typed and the bounds that parse would accept, so a range
// end can never name a date no document could carry.
func plausibleDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i, r := range s {
		if i == 4 || i == 7 {
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	earliest, latest := document.DateBounds()
	if s < earliest || s > latest {
		return false
	}
	m, _ := strconv.Atoi(s[5:7])
	d, _ := strconv.Atoi(s[8:10])
	return m >= 1 && m <= 12 && d >= 1 && d <= 31
}
