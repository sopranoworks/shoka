package vectorindex

import (
	"encoding/binary"
	"math"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// oldEncodeChunk is the schema-2 record layout, verbatim: an 8-byte header of
// StartLine/EndLine as big-endian uint32, then the vector. It is kept here, in a test,
// because the only way to assert that the reader refuses an old record is to be able to
// write one.
func oldEncodeChunk(startLine, endLine int, vec []float64) []byte {
	buf := make([]byte, 8+len(vec)*8)
	binary.BigEndian.PutUint32(buf[0:], uint32(startLine))
	binary.BigEndian.PutUint32(buf[4:], uint32(endLine))
	for i, f := range vec {
		binary.LittleEndian.PutUint64(buf[8+i*8:], math.Float64bits(f))
	}
	return buf
}

// TestAnOldRecordIsRefusedAndNotMisread is the assertion the format break requires.
//
// # What would go wrong without it
//
// The old decode derived the vector's length from the record's length — n = (len(v)-8)/8
// — so a reader with a 24-byte header reading an 8-byte-header record takes two of the
// vector's floats as spans and returns n-2 dimensions. Nothing downstream can tell: a
// cosine of a two-dimensions-shorter vector whose first values are gone is a number, in
// range, monotone, and completely wrong. That is the failure this test exists to make
// impossible — and it is why the refusal is proved rather than argued from the store's
// schema check, which is a different mechanism at a different level.
//
// The test asserts both halves: that decoding refuses, and — with the same bytes decoded
// by the OLD rule — that the misread it prevents is a plausible-looking vector rather
// than an obvious crash.
func TestAnOldRecordIsRefusedAndNotMisread(t *testing.T) {
	vec := []float64{0.5, -0.25, 0.125, 1}
	old := oldEncodeChunk(3, 9, vec)

	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)

	if _, ok := decodeChunk(ord[:], old); ok {
		t.Fatal("an old-format record was decoded; it must be refused")
	}

	// What refusing prevented: the old bytes read by the new arithmetic would have
	// produced a shorter vector that still looks like one.
	misreadN := (len(old) - chunkRecHeader) / 8
	if misreadN != len(vec)-2 {
		t.Fatalf("misread would give %d dimensions, expected %d — the premise has changed",
			misreadN, len(vec)-2)
	}
	if misreadN <= 0 {
		t.Fatal("the fixture's vector is too short for the misread to be silent; use a wider one")
	}

	// And a record this build wrote round-trips, so the refusal is about the format and
	// not about decoding being broken.
	fresh, ok := decodeChunk(ord[:], encodeChunk(ChunkVec{
		Ordinal: 7, StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130, Vector: vec,
	}))
	if !ok {
		t.Fatal("a record written by this build was refused")
	}
	if fresh.Ordinal != 7 || fresh.StartLine != 3 || fresh.EndLine != 9 ||
		fresh.StartByte != 40 || fresh.EndByte != 130 || len(fresh.Vector) != len(vec) {
		t.Fatalf("round trip lost something: %+v", fresh)
	}
	for i := range vec {
		if fresh.Vector[i] != vec[i] {
			t.Fatalf("vector[%d] = %v, want %v", i, fresh.Vector[i], vec[i])
		}
	}
}

// TestAStoreHoldingOldRecordsYieldsNoChunks is the same refusal one level up: a reader
// that reaches an old record through the store's own API gets NOTHING for that file,
// which is the "not yet embedded" state every caller already handles — not a chunk with
// a quietly truncated vector.
//
// Reaching an old record at all requires bypassing Open's schema check, which is what
// this test does deliberately: the schema bump is the first line of defence and this
// asserts the second.
func TestAStoreHoldingOldRecordsYieldsNoChunks(t *testing.T) {
	st, err := Create(filepath.Join(t.TempDir(), "v.db"), "ns", "proj", "m", 4)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _ = st.Close() }()

	// A file with one old-format chunk, written under the store's own key scheme.
	if err := st.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(chunksBucket))
		return b.Put(chunkKey("a.md", 0), oldEncodeChunk(0, 5, []float64{1, 0, 0, 0}))
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	chunks, err := st.FileChunks("a.md")
	if err != nil {
		t.Fatalf("FileChunks: %v", err)
	}
	if len(chunks) != 0 {
		t.Fatalf("FileChunks returned %d chunk(s) from an old-format record: %+v", len(chunks), chunks)
	}

	seen := 0
	if err := st.ForEachChunk(func(string, ChunkVec) { seen++ }); err != nil {
		t.Fatalf("ForEachChunk: %v", err)
	}
	if seen != 0 {
		t.Fatalf("ForEachChunk yielded %d old-format record(s)", seen)
	}
}
