package index

import (
	"encoding/binary"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// A document's line boundaries, settled when it lands and read back by a search that
// holds a byte position.
//
// # Why a bucket of its own, and not a field on IndexRecord
//
// It was a field on IndexRecord first, and the substring walk's allocations went from
// 6,191/op to 109,903/op — eighteen times — because reaching a field on that record means
// json.Unmarshal of the whole thing, and the whole thing is the file's full bigram set:
// hundreds of strings per file, allocated to read a []int beside them. lexical.go says
// exactly this about lex_docs ("specifically NOT a decode of IndexRecord"), for exactly
// this reason, and the measurement is what made the sentence concrete.
//
// So the line starts get the same treatment the statistics got: their own bucket, their
// own compact encoding, one point lookup, one allocation for the answer.
//
//	file_lines   path  ->  uvarint(len(etag)) etag uvarint(n) delta-uvarint × n
//
// # Why the etag rides with them
//
// Because a search must know whether these are the boundaries of the bytes it just read.
// The record's etag is the same hash, and reading it there would be the JSON decode this
// bucket exists to avoid — so one hash is written twice, deliberately, to keep the read
// to one lookup. They are written in the same transaction as the record, from the same
// bytes, so the two copies cannot disagree.
//
// # The deltas
//
// Line starts ascend, and the gaps are line lengths — small numbers, one or two bytes as
// uvarints, where an absolute offset in a long document is three or four. The decode is a
// running sum into one []int of known length.

const fileLinesBucket = "file_lines"

// LineIndex is where a document's lines begin, in bytes, with the etag of the bytes those
// boundaries describe. It is the WRITE side's value and the inspector's: a search never
// builds one, it asks LinesAt.
type LineIndex struct {
	Etag string
	// Starts is the byte offset at which each line begins, ascending, beginning with
	// 0 for line 0.
	Starts []int
}

// LineQuery asks which line a byte offset falls on in one document, and says which bytes
// the asker means: Etag is the hash of the content it just read, and the stored
// boundaries answer only if they were taken from exactly those bytes.
type LineQuery struct {
	Path   string
	Etag   string
	Offset int
}

// LinesAt answers every query, in order, in ONE read transaction.
//
// # Why a batch, and why it decodes nothing
//
// Because the caller is a walk with a matching file in hand and the per-file shape cost
// what walks always cost: a bbolt View per file is a transaction per file, which measured
// at ~15 allocations each — more than the answer is worth on a path whose whole point is
// that it stopped counting. One transaction per search, and the deltas are summed in
// place until they pass the offset, so an answer allocates nothing at all beyond the
// returned slice.
//
// A query whose document has no stored boundaries, or whose etag does not match them,
// answers 0: the absence of a position. Stale is not a smaller error than missing — the
// boundaries would be those of a document that no longer exists — so both answer the same
// way.
func (idx *Index) LinesAt(qs []LineQuery) []int {
	out := make([]int, len(qs))
	if len(qs) == 0 {
		return out
	}
	_ = idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(fileLinesBucket))
		if b == nil {
			return nil
		}
		for i, q := range qs {
			np := normalizePath(q.Path)
			if np == "" || q.Offset <= 0 {
				continue
			}
			v := b.Get([]byte(np))
			if v == nil {
				continue
			}
			rest, ok := afterEtag(v, q.Etag)
			if !ok {
				continue
			}
			out[i] = lineAt(rest, q.Offset)
		}
		return nil
	})
	return out
}

// lineAt is the ONE place a byte offset becomes a line: the deltas are summed until the
// running start passes off, and the line is the one before that. Nothing is allocated and
// the document is not touched — the only bytes read are the ones written when it landed.
func lineAt(v []byte, off int) int {
	count, k := binary.Uvarint(v)
	if k <= 0 {
		return 0
	}
	v = v[k:]
	at, line := 0, 0
	for i := 0; i < int(count); i++ {
		d, dk := binary.Uvarint(v)
		if dk <= 0 {
			return line
		}
		at += int(d)
		if at > off {
			return i - 1
		}
		line = i
		v = v[dk:]
	}
	return line
}

// afterEtag returns the bytes following the stored etag if it equals want, without
// materialising it. A stored entry with no etag matches nothing, so an entry written
// without one can never authorise a position.
func afterEtag(v []byte, want string) ([]byte, bool) {
	n, k := binary.Uvarint(v)
	if k <= 0 || uint64(len(v)-k) < n || n == 0 {
		return nil, false
	}
	if int(n) != len(want) || string(v[k:k+int(n)]) != want {
		return nil, false
	}
	return v[k+int(n):], true
}

func encodeLines(li LineIndex) []byte {
	buf := make([]byte, 0, binary.MaxVarintLen64*2+len(li.Etag)+len(li.Starts)*2)
	buf = binary.AppendUvarint(buf, uint64(len(li.Etag)))
	buf = append(buf, li.Etag...)
	buf = binary.AppendUvarint(buf, uint64(len(li.Starts)))
	prev := 0
	for _, s := range li.Starts {
		if s < prev {
			// Not reachable from the scan, which only ever moves forward; encoding
			// it would silently produce a different sequence on the way back.
			return nil
		}
		buf = binary.AppendUvarint(buf, uint64(s-prev))
		prev = s
	}
	return buf
}

func decodeLines(v []byte) (LineIndex, bool) {
	n, k := binary.Uvarint(v)
	if k <= 0 || uint64(len(v)-k) < n {
		return LineIndex{}, false
	}
	li := LineIndex{Etag: string(v[k : k+int(n)])}
	v = v[k+int(n):]

	starts, ok := decodeStarts(v)
	if !ok {
		return LineIndex{}, false
	}
	li.Starts = starts
	return li, true
}

// decodeStarts sums the deltas into one slice of the recorded length.
func decodeStarts(v []byte) ([]int, bool) {
	count, k := binary.Uvarint(v)
	if k <= 0 {
		return nil, false
	}
	v = v[k:]
	starts := make([]int, count)
	at := 0
	for i := range starts {
		d, dk := binary.Uvarint(v)
		if dk <= 0 {
			return nil, false
		}
		at += int(d)
		starts[i] = at
		v = v[dk:]
	}
	return starts, true
}

// Lines returns the recorded boundaries for a path, decoded. It is the inspector — the
// round-trip and the fixtures use it; a search uses LinesAt, which never builds this.
// An absent, undecodable or bucketless entry is the zero LineIndex and not an error.
func (idx *Index) Lines(p string) (LineIndex, error) {
	np := normalizePath(p)
	if np == "" {
		return LineIndex{}, nil
	}
	var li LineIndex
	err := idx.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(fileLinesBucket))
		if b == nil {
			return nil
		}
		v := b.Get([]byte(np))
		if v == nil {
			return nil
		}
		li, _ = decodeLines(v)
		return nil
	})
	return li, err
}

func putLines(tx *bolt.Tx, np string, li LineIndex) error {
	b, err := tx.CreateBucketIfNotExists([]byte(fileLinesBucket))
	if err != nil {
		return err
	}
	enc := encodeLines(li)
	if enc == nil {
		return fmt.Errorf("index: line starts for %q do not ascend", np)
	}
	return b.Put([]byte(np), enc)
}

func deleteLines(tx *bolt.Tx, np string) error {
	b := tx.Bucket([]byte(fileLinesBucket))
	if b == nil {
		return nil
	}
	return b.Delete([]byte(np))
}

func replaceAllLines(tx *bolt.Tx, lines map[string]LineIndex) error {
	if b := tx.Bucket([]byte(fileLinesBucket)); b != nil {
		if err := tx.DeleteBucket([]byte(fileLinesBucket)); err != nil {
			return err
		}
	}
	b, err := tx.CreateBucket([]byte(fileLinesBucket))
	if err != nil {
		return err
	}
	for p, li := range lines {
		np := normalizePath(p)
		if np == "" {
			continue
		}
		enc := encodeLines(li)
		if enc == nil {
			return fmt.Errorf("index: line starts for %q do not ascend", np)
		}
		if err := b.Put([]byte(np), enc); err != nil {
			return err
		}
	}
	return nil
}
