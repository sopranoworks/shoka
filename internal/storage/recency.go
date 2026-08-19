package storage

import (
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/search"
)

// recencyKey is the ordering key a document's postings are written under: the eight
// bytes that decide where that document sits in each of its terms' key ranges.
//
// # Why an inverted date, and why fixed width
//
// bbolt is a B+tree and a cursor walks a range ASCENDING, so "newest first" has to be an
// ascending order over something. It is the date's nine's-complement: 2026-08-18 becomes
// "79739181", 2025-01-01 becomes "79749898", and the later date sorts first because every
// digit is smaller. Eight bytes, always, so the path that follows it in the key begins at
// a known offset for every reader (index.OrderKeyLen).
//
// # A document with no date in its name
//
// It gets datelessKey — the complement of 00000000, which is the largest key and
// therefore the last position. That is a decision and it is stated: a dateless document
// is treated as the oldest, so a corpus that dates its documents is never crowded out by
// one that does not. It is not a sentinel anything reads; it is a position in an order,
// and it is the position that puts such a document outside every date range.
//
// # The date comes from one parse
//
// document.NewFileRef is the only thing in this repository that parses a date out of a
// basename, and this calls it. There is no second parser here, and the index package —
// which places this key — has none either: it takes eight opaque bytes and neither knows
// nor asks what makes one document newer than another.
func recencyKey(rel string) string {
	date, ok := document.NewFileRef(rel).Date()
	if !ok {
		return datelessKey
	}
	k, ok := orderKeyOf(date)
	if !ok {
		return datelessKey
	}
	return k
}

// datelessKey is where a document with no date in its name sits: after every dated one.
//
// It is the complement of 00000000, and no dated document can reach it — document's own
// parse accepts years 1900..2999 only (document.DateBounds), so every dated key begins
// with '7' or '8'. That gap is not decoration: it is what makes "a dateless document is
// outside every date range" a property of the KEY rather than a check somebody has to
// remember, because the widest bounds a range can produce still stop short of here.
const datelessKey = "99999999"

// orderKeyOf is the ordering key for a normalized YYYY-MM-DD label: its eight digits,
// nine's-complemented, so a later date sorts first.
//
// It is the one derivation, and both callers of it are here — the key a document's
// postings are WRITTEN under, and the bounds a narrowed search READS between. Two
// derivations of this would be two ways for a written key and a searched range to
// disagree about the same date.
func orderKeyOf(date string) (string, bool) {
	var b strings.Builder
	b.Grow(index.OrderKeyLen)
	for _, r := range date {
		if r < '0' || r > '9' {
			continue // the separators; the eight digits are the key
		}
		b.WriteByte(byte('9' - (r - '0')))
	}
	if b.Len() != index.OrderKeyLen {
		// A label that is not eight digits is not a date this rule can order by.
		return "", false
	}
	return b.String(), true
}

// recencyBounds is the ordering-key range a date range maps to: the pair that bounds a
// term's posting walk to the documents inside it.
//
// The keys descend as the dates ascend, so the ends SWAP — the range's LATEST date gives
// the smallest key and therefore the walk's start, and its earliest date gives the
// largest and therefore its end. An unset range gives two empty strings, which is an
// unbounded walk and not a range that holds nothing.
//
// A dateless document is outside every set range, and this is where that is true by
// construction: both ends come from real labels within document.DateBounds, so the widest
// possible hi is the key of 1900-01-01 and datelessKey is past it.
func recencyBounds(w search.Within) (lo, hi string) {
	if !w.Set() {
		return "", ""
	}
	lo, _ = orderKeyOf(w.To())
	hi, _ = orderKeyOf(w.From())
	return lo, hi
}
