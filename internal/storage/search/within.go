package search

import (
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/internal/storage/recency"
)

// ErrDateRange is a date that is not a date, or a range whose ends are the wrong way
// round. It is refused at the door, like every other member of the field: a stage
// downstream must never be handed a bound nothing validated.
var ErrDateRange = errors.New("search: from/to must be YYYY-MM-DD, with from no later than to")

// Within is WHICH PART OF THE CORPUS is being looked at: the range of dates within which
// a document must have LANDED for the question to be asked of it.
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
// the door, with the corresponding end of what the ordering can express
// (recency.EarliestLabel / recency.LatestLabel). So a set range is always a closed
// interval of labels, every consumer compares two bounds rather than branching on
// absence, and the ONE place that knows how open an open end is is this constructor.
//
// # The zero value is the whole corpus
//
// Not "an empty range that holds nothing" — the absent range, which is what a question
// asked of everything opens with. Every document is inside it, and a walk given it is
// bounded by nothing.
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
	if from == "" {
		from = recency.EarliestLabel
	}
	if to == "" {
		to = recency.LatestLabel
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

// plausibleDate is the label check at the door, and it is only the door: what a label
// MEANS — which instants it bounds, and therefore which labels can be bounds at all —
// belongs to recency, and this asks it rather than restating it. A range end that the
// ordering could not place is refused here so that no stage downstream is handed a bound
// nothing validated.
func plausibleDate(s string) bool { return recency.ValidLabel(s) }
