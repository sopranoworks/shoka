package storage

import (
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/index"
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
// It gets "99999999" — the complement of 00000000, which is the largest key and therefore
// the last position. That is a decision and it is stated: a dateless document is treated
// as the oldest, so a corpus that dates its documents is never crowded out by one that
// does not. It is not a sentinel anything reads; it is a position in an order.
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
		return strings.Repeat("9", index.OrderKeyLen)
	}
	var b strings.Builder
	b.Grow(index.OrderKeyLen)
	for _, r := range date {
		if r < '0' || r > '9' {
			continue // the separators; the eight digits are the key
		}
		b.WriteByte(byte('9' - (r - '0')))
	}
	if b.Len() != index.OrderKeyLen {
		// A parsed date that is not eight digits is not a date this rule can order by.
		return strings.Repeat("9", index.OrderKeyLen)
	}
	return b.String()
}
