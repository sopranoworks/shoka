// Package recency decides WHEN a document is.
//
// One module holds the whole of that decision: what a document's order is given the
// instant its commit landed, how that order becomes the fixed-width sortable key the
// postings are written under, what a date range's bounds are as keys, whether a document
// is inside a range for the walks that have no cursor to stop, and what a document with
// no landed commit does. Before this it was four places — an order key derived from a
// filename, a bounds function beside it, a membership test on the field's range, and a
// constant for the undated document — each of which could be changed without the others
// noticing.
//
// # It is the LANDED instant, not the document's own claim
//
// The order used to come from the date in the basename, so a document's position was
// what it CALLED itself rather than when it arrived, and a document whose name carried
// no date fell outside every range however recently it had been written. The instant a
// document arrived is recorded, per live path, when its commit lands
// (storage.commitTimesApply -> catalog's _commit_times). This module is handed that
// instant; it does not read the record itself, because the record lives in a package
// that depends on this one.
//
// # It imports nothing but the standard library
//
// Deliberately. search.Within is CTX — validated at the door, fixed when the field
// opens — and it asks this module what a label may be and what its ends mean, so this
// module must not ask search anything back.
package recency

import "time"

// KeyLen is the width, in bytes, of an ordering key. Every key this module produces is
// exactly this long, which is what lets a reader of a posting key find the path at a
// fixed offset without a separator the path could contain.
//
// It is exported because the index RECEIVES it: that package places these bytes and is
// told how many there are, rather than declaring a width of its own that this module
// would have to agree with.
const KeyLen = 14

// The layout, and why this one.
//
// A key is the nine's complement of the instant rendered in UTC as YYYYMMDDhhmmss. The
// complement is what makes "newest first" an ASCENDING order: bbolt is a B+tree and a
// cursor walks a range ascending, so the order a retrieval sees is the order the key
// imposes, and a later instant has to produce a smaller key. Digits rather than packed
// binary because a key is compared as bytes either way and this one can be read in a
// hex dump and typed into a test.
//
// Seconds, because that is the precision git persists: a commit's signature time is
// serialised as unix seconds, so a key with a sub-second component would be claiming a
// precision the object it came from does not hold (storage.gitPersistedInstant, which
// truncates the record for the same reason).
const instantLayout = "20060102150405"

// unlandedKey is where a document with no landed commit sits: BEFORE every landed one.
//
// It is the complement of "99999999999999", a rendering no clock produces, so no landed
// document can reach it. That gap is the whole of the rule about such a document, and it
// is a property of the KEY rather than a check somebody has to remember in two places:
//
//   - it sorts FIRST, because a document that has just been written and whose commit has
//     not landed yet IS the newest thing in the corpus — which is the population this
//     state actually has in a healthy store, the microseconds between the write API
//     recording the postings and the walworker landing the commit;
//   - it is inside NO range, because the earliest key any range can start at is the
//     complement of 9999-12-31 23:59:59 (see LatestLabel), which is larger than this.
//     The cursor's seek passes it and Range.Holds — the same comparison — refuses it.
const unlandedKey = "00000000000000"

// EarliestLabel and LatestLabel are how an OPEN end of a range is filled, and the bounds
// a range end must lie within. They are the widest labels this key can express, so a
// range end is never a date the order could not place.
const (
	EarliestLabel = "0001-01-01"
	LatestLabel   = "9999-12-31"
)

// earliestInstant and latestInstant are those two labels' extreme instants, rendered.
// They are what At clamps to, which is why no landed document can reach unlandedKey: the
// complement of the earliest is 99989898999999 and of the latest 00008768764040, and the
// unlanded key sits below both.
const (
	earliestInstant = "00010101000000"
	latestInstant   = "99991231235959"
)

// Order is a document's position in the corpus's newest-first order.
//
// # It cannot be built outside this package
//
// The field is unexported and there is no exported conversion to this type, so no other
// package can derive an order, complement a digit, or invent a key of the right width.
// What another package can do is receive one and hand its bytes to the thing that places
// them (Key), which is the one deliberate opening.
//
// # Its zero value is the unlanded document
//
// Not an unexamined state: a document with no landed commit and a document nobody has
// asked about have the same order, because "no instant is recorded for this path" is the
// only way either arises. Unlanded() spells it where saying so is clearer.
type Order struct {
	key string
}

// At is the order of a document whose commit landed at t.
//
// An instant outside the range the layout can render is clamped to the nearest end
// rather than refused: this is an ORDER, and every document must have one. A commit
// timestamp that far out is a corrupt signature, and the answer to it is a position at
// the end of the corpus, not a search that fails.
func At(t time.Time) Order {
	u := t.UTC()
	if y := u.Year(); y < 1 {
		return Order{key: complement(earliestInstant)}
	} else if y > 9999 {
		return Order{key: complement(latestInstant)}
	}
	return Order{key: complement(u.Format(instantLayout))}
}

// AtDay is the order of a document whose time is a DAY and not an instant — the date it
// writes into its own name, which carries no time of day.
//
// It is the day's first second, and that is a decision. A bare date read as an instant is
// conventionally its midnight; it puts such a document at the OLDEST end of its own day,
// so an instant recorded within that day sorts newer, which is what more precision ought
// to buy; and it agrees with the range, whose lower bound is exactly this (RangeOf takes
// `from` at 00:00:00), so a document dated D is inside a range that begins at D.
//
// A label this module would not accept is unlanded. It cannot arrive — the only producer
// of one is document's own parse — and a defined answer beats a key of the wrong width.
func AtDay(label string) Order {
	if !ValidLabel(label) {
		return Unlanded()
	}
	return Order{key: complement(digitsOf(label) + "000000")}
}

// Unlanded is the order of a document with no landed commit: the write-API window before
// its commit lands, a best-effort record write that failed, or a path the record does not
// cover. See unlandedKey for what that position is and why.
func Unlanded() Order { return Order{} }

// Key is the bytes the index places, exactly KeyLen of them. It is the one way an order
// leaves this package, and the receiver treats them as opaque.
func (o Order) Key() string {
	if o.key == "" {
		return unlandedKey
	}
	return o.key
}

// Landed reports whether this order came from a recorded instant. Nothing in the walk
// needs it — Key and Range.Holds already place an unlanded document — and it exists so a
// test and a log line can say which case they are looking at.
func (o Order) Landed() bool { return o.key != "" }

// String is Key, so a log line and a test failure spell the position rather than the
// struct.
func (o Order) String() string { return o.Key() }

// Range is a date range as ORDERING KEYS: the pair that bounds a term's posting walk, and
// the same pair that decides membership for the walks with no cursor to bound.
//
// The zero value is the unset range — the whole corpus — which bounds nothing and holds
// everything.
type Range struct {
	lo, hi string
}

// RangeOf maps a pair of normalized YYYY-MM-DD labels to the key range they bound. Two
// empty labels are the unset range. An open end is filled with EarliestLabel or
// LatestLabel, so a set range is always closed and every consumer compares two keys
// rather than branching on absence.
//
// # The ends SWAP
//
// The keys descend as the instants ascend, so the range's LATEST date gives the SMALLEST
// key and therefore the walk's start, and its earliest date gives the largest and
// therefore its end. The latest date is taken at the last second of its day and the
// earliest at the first, so both labels name whole days.
//
// A label this module would not accept (ValidLabel) is treated as the open end on that
// side. It cannot arrive here — search.ParseWithin refuses one at the door — and the
// alternative to a defined answer is a bound of the wrong width, which the index would
// then ignore silently.
func RangeOf(from, to string) Range {
	if from == "" && to == "" {
		return Range{}
	}
	if !ValidLabel(from) {
		from = EarliestLabel
	}
	if !ValidLabel(to) {
		to = LatestLabel
	}
	return Range{
		lo: complement(digitsOf(to) + "235959"),
		hi: complement(digitsOf(from) + "000000"),
	}
}

// Set reports whether a range was asked for at all.
func (r Range) Set() bool { return r.lo != "" }

// Bounds is the key range a cursor walks: seek to lo, stop at the first key past hi. On
// an unset range both are empty, which is an unbounded walk and not a range that holds
// nothing.
func (r Range) Bounds() (lo, hi string) { return r.lo, r.hi }

// Holds reports whether a document at this order is inside the range.
//
// It is the SAME comparison the cursor makes — the key against the same two bounds — so
// the walks that have no key order to stop at (the substring walk, the cosine scan) and
// the walk that does cannot disagree about which documents a narrowed search is over.
// An unlanded document is refused by that one comparison and needs no case of its own.
func (r Range) Holds(o Order) bool {
	if !r.Set() {
		return true
	}
	k := o.Key()
	return k >= r.lo && k <= r.hi
}

// ValidLabel reports whether s is a YYYY-MM-DD label this module can turn into a bound:
// the shape, the calendar's own limits on the month and day fields, and the widest years
// the key can express.
//
// It is here and not in the caller because a range end that this module cannot place is
// this module's question. The caller validates the request at the door and calls this;
// it does not reimplement it.
func ValidLabel(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	if s < EarliestLabel || s > LatestLabel {
		return false
	}
	month := int(s[5]-'0')*10 + int(s[6]-'0')
	day := int(s[8]-'0')*10 + int(s[9]-'0')
	return month >= 1 && month <= 12 && day >= 1 && day <= 31
}

// digitsOf strips a label's separators, leaving its eight digits.
func digitsOf(label string) string {
	return label[0:4] + label[5:7] + label[8:10]
}

// complement is the nine's complement of a digit string: the one place in this
// repository where a digit is complemented, and the reason a later instant sorts first.
func complement(digits string) string {
	b := make([]byte, len(digits))
	for i := 0; i < len(digits); i++ {
		b[i] = '9' - (digits[i] - '0')
	}
	return string(b)
}
