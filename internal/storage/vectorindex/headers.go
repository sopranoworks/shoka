package vectorindex

import (
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// headerBlock is the LARGEST block an arena allocates, and the block a corpus walk
// starts at. fileHeaderBlock is where a single file's read starts, because most
// files hold a handful of chunks and a walk-sized block for three of them is 2 KiB
// bought to use 96 bytes. Neither is a tuning constant: they trade the number of
// allocations against bytes bought and never used, and against what a single
// surviving chunk pins — all three stated on headerArena.
//
// A read that outgrows its first block doubles up to headerBlock, so a file with
// fifty chunks pays four allocations rather than thirteen, and no read has to know
// its size in advance.
//
// # Why 63 and not 64
//
// A header holds a slice, so an array of them is a pointer-bearing object, and Go
// gives those an 8-byte allocation header. Sixty-four headers ask for 2,048 bytes,
// which with that header is 2,056 and lands in the 2,304-byte size class: 256 bytes
// per block bought and never used. Sixty-three ask for 2,016, which fits the 2,048
// class whole — the same one allocation, 6 KiB less per corpus walk on the 500-file
// fixture, and the same 24 blocks for its 1,500 records.
//
// Measured, not reasoned: make([]EvaluationVector, 63) costs 2,048 bytes and
// make([]EvaluationVector, 64) costs 2,304. Being wrong about an allocator detail
// like this costs bytes, never correctness — if a future toolchain changes the
// rounding, the arithmetic in the report moves and nothing else does.
const (
	headerBlock     = 63
	fileHeaderBlock = 4
)

// headerArena hands out EvaluationVector headers from backing arrays it allocates a
// block at a time.
//
// # Why it exists
//
// A decoded chunk carries its vector as a POINTER, because nil says "no vector" once
// and unambiguously. So every record read needs a header somewhere, and read one at a
// time that is one 32-byte allocation per record — 1,500 per search on the 500-file
// fixture, which the 2026-08-13 reading measured and left standing.
//
// The records are not read one at a time, though. FileChunks reads a whole file's
// chunks in one call and ForEachChunk walks the store, so a batch's headers come from
// one array and each chunk points into it.
//
// # What a surviving chunk pins
//
// A backing array lives as long as ANY header in it is reachable, so a chunk that
// outlives its batch — the best chunk of a file, carried into a ranking — pins its
// whole block: at most headerBlock headers (2 KiB), and for the file reads that
// actually produce survivors, the first block of fileHeaderBlock (136 bytes).
//
// It does not pin the other records' VECTORS. Those are separate allocations, one
// per record, and they are collected as usual — 6 KiB each on the fixture, sixty
// times the headers a survivor holds onto.
type headerArena struct {
	// buf is the current block. Handing out a header from it is what keeps it
	// alive; replacing it here does not free the previous one while any chunk still
	// points into it, which is exactly the property the note above is about.
	buf  []vector.EvaluationVector
	next int
	// block is how many headers the NEXT array holds. A producer sets it to the
	// size its reads usually are; it doubles per array up to headerBlock, so a read
	// that turns out to be large stops paying per small block. Zero means
	// headerBlock, which is what a corpus walk wants from the first array.
	block int
}

// take returns storage for one header.
//
// It is called only AFTER a record has been accepted, so a refused record consumes
// no slot and a file whose records are all unreadable allocates nothing at all.
func (a *headerArena) take() *vector.EvaluationVector {
	if a.next == len(a.buf) {
		n := a.block
		if n <= 0 {
			n = headerBlock
		}
		a.buf = make([]vector.EvaluationVector, n)
		a.next = 0
		if n *= 2; n > headerBlock {
			n = headerBlock
		}
		a.block = n
	}
	h := &a.buf[a.next]
	a.next++
	return h
}

// windowArena hands out document.Window slots from backing arrays it allocates a block
// at a time — the same arrangement headerArena is, for the same record read.
//
// # Why a second arena
//
// A decoded chunk holds its windows as a slice, and on the ordinary path that slice is
// one element long: a part the embedder took whole. Allocating it per record would put
// one allocation per record back on every file read and every corpus walk — the shape
// headerArena was written to remove — so a batch's windows come from one array too, and
// a chunk's slice is a sub-slice of it. A several-window chunk takes as many contiguous
// slots as it has windows.
//
// What a surviving chunk pins is the same as for the headers: the block its windows sit
// in, at most headerBlock windows (24 bytes each), and not the other records' vectors.
type windowArena struct {
	buf   []document.Window
	next  int
	block int
}

// take returns storage for k contiguous windows. A run that does not fit in what is left
// of the current block starts a new one; the block size doubles per array up to
// headerBlock, and a run longer than a block gets an array of its own size.
func (wa *windowArena) take(k int) []document.Window {
	if wa.next+k > len(wa.buf) {
		n := wa.block
		if n <= 0 {
			n = headerBlock
		}
		if n < k {
			n = k
		}
		wa.buf = make([]document.Window, n)
		wa.next = 0
		if n *= 2; n > headerBlock {
			n = headerBlock
		}
		wa.block = n
	}
	out := wa.buf[wa.next : wa.next+k : wa.next+k]
	wa.next += k
	return out
}
