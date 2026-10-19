package vectorindex

import (
	"encoding/binary"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// storedChunk builds the document.Chunk a record round-trips through, for fixtures.
func storedChunk(t *testing.T, path string, ordinal int, span document.Span, vals []float64) document.Chunk {
	t.Helper()
	ev, err := vector.New(vals)
	if err != nil {
		t.Fatalf("fixture vector: %v", err)
	}
	ch, err := document.NewStoredChunk(document.NewFileRef(path), ordinal, span, []document.Window{{Vec: ev}}, "", false)
	if err != nil {
		t.Fatalf("fixture chunk: %v", err)
	}
	return ch
}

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
// — so a reader with a wider header reading an 8-byte-header record takes some of the
// vector's floats as header words and returns fewer dimensions. Nothing downstream can
// tell: a cosine of a shorter vector whose first values are gone is a number, in range,
// monotone, and completely wrong. That is the failure this test exists to make
// impossible — and it is why the refusal is proved rather than argued from the store's
// schema check, which is a different mechanism at a different level.
//
// RESTATED 2026-09-02 (schema 4, one chunk, several vectors). The header is 32 bytes
// now, so the misread the schema-2 record would suffer under this build's arithmetic is
// three dimensions short rather than two; the test used to assert exactly two and would
// have called that "the premise has changed". The premise did not change — the misread
// is still a plausible-looking shorter vector — and what is asserted is that it is a
// SHORTER VECTOR AND NOT A CRASH, at whatever width this header leaves.
//
// The test asserts both halves: that decoding refuses, and — with the same bytes decoded
// by the OLD rule — that the misread it prevents is a plausible-looking vector rather
// than an obvious crash.
func TestAnOldRecordIsRefusedAndNotMisread(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnOldRecordIsRefusedAndNotMisread")()
	vec := []float64{0.5, -0.25, 0.125, 1, 2}
	old := oldEncodeChunk(3, 9, vec)

	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)

	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], old); ok {
		t.Fatal("an old-format record was decoded; it must be refused")
	}

	// What refusing prevented: the old bytes read by a length-deriving arithmetic over
	// this header would have produced a SHORTER vector that still looks like one. (Until
	// 2026-09-06 this asserted the exact misread width; the header is 36 bytes now, which
	// is not a whole number of floats past the old 8, so the misread would floor — what
	// matters, and what is asserted, is that it is silent: some dimensions, fewer.)
	misreadN := (len(old) - chunkRecHeader) / 8
	if misreadN <= 0 || misreadN >= len(vec) {
		t.Fatalf("the misread would give %d dimensions of %d; the fixture no longer poses a silent misread",
			misreadN, len(vec))
	}

	// And a record this build wrote round-trips, so the refusal is about the format and
	// not about decoding being broken.
	want := storedChunk(t, "a.md", 7, document.Span{StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130}, vec)
	fresh, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], encodeChunk(want))
	if !ok {
		t.Fatal("a record written by this build was refused")
	}
	span := fresh.Span()
	if fresh.Part().Ordinal() != 7 || span.StartLine != 3 || span.EndLine != 9 ||
		span.StartByte != 40 || span.EndByte != 130 || fresh.Vector().Width() != len(vec) {
		t.Fatalf("round trip lost something: %+v", fresh)
	}
	for i := range vec {
		if fresh.Vector().Values()[i] != vec[i] {
			t.Fatalf("vector[%d] = %v, want %v", i, fresh.Vector().Values()[i], vec[i])
		}
	}
	if math.Float64bits(fresh.Vector().Norm()) != math.Float64bits(want.Vector().Norm()) {
		t.Fatalf("the stored norm did not round-trip bit-identically: %v vs %v",
			fresh.Vector().Norm(), want.Vector().Norm())
	}
}

// schema3EncodeChunk is the schema-3 record layout, verbatim: the "SHK3" magic, the
// norm-bearing layout word, the four span words, ONE vector and its norm. Kept here, in a
// test, for the same reason oldEncodeChunk is: the only way to assert that this build
// refuses the previous format is to be able to write one.
func schema3EncodeChunk(span document.Span, vec []float64, norm float64) []byte {
	buf := make([]byte, 24+len(vec)*8+8)
	binary.BigEndian.PutUint32(buf[0:], 0x53484B33) // "SHK3"
	binary.BigEndian.PutUint32(buf[4:], 1)
	binary.BigEndian.PutUint32(buf[8:], uint32(span.StartLine))
	binary.BigEndian.PutUint32(buf[12:], uint32(span.EndLine))
	binary.BigEndian.PutUint32(buf[16:], uint32(span.StartByte))
	binary.BigEndian.PutUint32(buf[20:], uint32(span.EndByte))
	for i, f := range vec {
		binary.LittleEndian.PutUint64(buf[24+i*8:], math.Float64bits(f))
	}
	binary.LittleEndian.PutUint64(buf[24+len(vec)*8:], math.Float64bits(norm))
	return buf
}

// TestASchema3RecordIsRefusedAndNotMisread is the same assertion for the format this
// build replaced (2026-09-02, schema 3 → 4). A schema-3 record is one vector after a
// 24-byte header; read as a schema-4 record it would take the first float's bytes as the
// window count and the width and go wherever those said. It is refused on its MAGIC,
// before any of that is read, and the length check behind the magic is a second line.
func TestASchema3RecordIsRefusedAndNotMisread(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASchema3RecordIsRefusedAndNotMisread")()
	vec := []float64{0.5, -0.25, 0.125, 1}
	ev, err := vector.New(vec)
	if err != nil {
		t.Fatal(err)
	}
	old := schema3EncodeChunk(document.Span{StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130}, vec, ev.Norm())
	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], old); ok {
		t.Fatal("a schema-3 record was decoded; it must be refused")
	}
	// The second line: the same bytes with the magic forged. What the header would then
	// say for K and n is the first component's low and high words, and the length is
	// not what those imply — so the record is refused by the check rather than read at
	// some width the bytes happened to spell.
	forged := append([]byte(nil), old...)
	binary.BigEndian.PutUint32(forged[0:], chunkRecMagic)
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], forged); ok {
		t.Fatal("a schema-3 record with a forged magic was decoded; the length check is not holding")
	}
}

// schema4EncodeChunk is the schema-4 record layout, verbatim: the "SHK4" magic, the
// layout word, the two spans, K and n in a 32-byte header, then K windows of offset,
// length, floats and norm — everything this record has EXCEPT the flags word. Kept here,
// in a test, for the reason the two older encoders are: the only way to assert that the
// reader refuses it is to be able to write one.
func schema4EncodeChunk(span document.Span, vec []float64, norm float64) []byte {
	const hdr = 32
	buf := make([]byte, hdr+windowRecHeader+len(vec)*8+8)
	binary.BigEndian.PutUint32(buf[0:], 0x53484B34) // "SHK4"
	binary.BigEndian.PutUint32(buf[4:], chunkRecLayout)
	binary.BigEndian.PutUint32(buf[8:], uint32(span.StartLine))
	binary.BigEndian.PutUint32(buf[12:], uint32(span.EndLine))
	binary.BigEndian.PutUint32(buf[16:], uint32(span.StartByte))
	binary.BigEndian.PutUint32(buf[20:], uint32(span.EndByte))
	binary.BigEndian.PutUint32(buf[24:], 1)
	binary.BigEndian.PutUint32(buf[28:], uint32(len(vec)))
	binary.BigEndian.PutUint32(buf[hdr:], 0)              // the window's offset
	binary.BigEndian.PutUint32(buf[hdr+4:], uint32(1382)) // its length
	at := hdr + windowRecHeader
	for i, f := range vec {
		binary.LittleEndian.PutUint64(buf[at+i*8:], math.Float64bits(f))
	}
	binary.LittleEndian.PutUint64(buf[at+len(vec)*8:], math.Float64bits(norm))
	return buf
}

// TestASchema4RecordIsRefusedAndNotMisread is the format break of 2026-09-06 (a flags
// word; the chunk is closed or it is not), asserted the way the two before it are.
//
// # What would go wrong without it
//
// The schema-5 header is the schema-4 header plus one word, and that word sits exactly
// where a schema-4 record's FIRST WINDOW OFFSET sits. A decoder that took a SHK4 record
// at the new width would read that offset as the flags — 0 for the ordinary window, so a
// perfectly plausible "open" — then the window's length as the next window's offset, and
// the floats one word out of step. The cosine of a vector one word out of step is a
// number. So the record is refused by its magic, and a record whose magic is forged is
// refused by the length check, since a 32-byte header's total is never what a 36-byte
// header's K and n imply.
func TestASchema4RecordIsRefusedAndNotMisread(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASchema4RecordIsRefusedAndNotMisread")()
	vec := []float64{0.5, -0.25, 0.125, 1}
	ev, err := vector.New(vec)
	if err != nil {
		t.Fatal(err)
	}
	old := schema4EncodeChunk(document.Span{StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130}, vec, ev.Norm())
	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], old); ok {
		t.Fatal("a schema-4 record was decoded; it must be refused")
	}
	forged := append([]byte(nil), old...)
	binary.BigEndian.PutUint32(forged[0:], chunkRecMagic)
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], forged); ok {
		t.Fatal("a schema-4 record with a forged magic was decoded; the length check is not holding")
	}
	// And the same chunk written by this build round-trips, closed and open alike.
	for _, closed := range []bool{false, true} {
		want, err := document.NewStoredChunk(document.NewFileRef("a.md"), 7,
			document.Span{StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130},
			[]document.Window{{Length: 90, Vec: ev}}, "", closed)
		if err != nil {
			t.Fatal(err)
		}
		fresh, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], encodeChunk(want))
		if !ok {
			t.Fatal("a record written by this build was refused")
		}
		if fresh.Closed() != closed {
			t.Fatalf("closed=%v did not round-trip: got %v", closed, fresh.Closed())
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
	defer testspan.Open(t, testspan.Assert, "TestAStoreHoldingOldRecordsYieldsNoChunks")()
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
	if err := st.ForEachChunk(func(document.Chunk) { seen++ }); err != nil {
		t.Fatalf("ForEachChunk: %v", err)
	}
	if seen != 0 {
		t.Fatalf("ForEachChunk yielded %d old-format record(s)", seen)
	}
}

// normlessEncodeChunk is the record layout this unreleased branch briefly carried:
// the 24-byte magic header with the reserved word at ZERO, floats, and no trailing
// norm. Kept here, in a test, for the same reason oldEncodeChunk is: the only way to
// assert that the reader refuses it is to be able to write one.
func normlessEncodeChunk(startLine, endLine, startByte, endByte int, vec []float64) []byte {
	// RESTATED 2026-09-02 (schema 4): the same record, in this header's shape — one
	// window, honestly counted, with no norm at its tail. buf[4:8] is left zero: the
	// reserved word before it became the layout revision.
	buf := make([]byte, chunkRecHeader+windowRecHeader+len(vec)*8)
	binary.BigEndian.PutUint32(buf[0:], chunkRecMagic)
	binary.BigEndian.PutUint32(buf[8:], uint32(startLine))
	binary.BigEndian.PutUint32(buf[12:], uint32(endLine))
	binary.BigEndian.PutUint32(buf[16:], uint32(startByte))
	binary.BigEndian.PutUint32(buf[20:], uint32(endByte))
	binary.BigEndian.PutUint32(buf[24:], 1)
	binary.BigEndian.PutUint32(buf[28:], uint32(len(vec)))
	for i, f := range vec {
		binary.LittleEndian.PutUint64(buf[chunkRecHeader+windowRecHeader+i*8:], math.Float64bits(f))
	}
	return buf
}

// TestANormlessRecordIsRefusedAndNotMisread extends the format-break defence to the
// norm-bearing layout, and the reason it MUST exist is that length cannot do it: a
// trailing norm is 8 bytes — exactly one float — so a norm-less record of n+1
// components has the same length as a norm-bearing record of n. Read by the new
// arithmetic it would lose its last component into the norm slot and hand back a
// vector one dimension short whose every cosine is a plausible number. The layout
// word is what makes the refusal a property of the record.
func TestANormlessRecordIsRefusedAndNotMisread(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANormlessRecordIsRefusedAndNotMisread")()
	vec := []float64{0.5, -0.25, 0.125, 1}
	normless := normlessEncodeChunk(3, 9, 40, 130, vec)

	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)

	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], normless); ok {
		t.Fatal("a norm-less record was decoded; it must be refused")
	}

	// RESTATED 2026-09-02 (schema 4). Under schema 3 the misread being prevented was
	// decided by LENGTH ALONE: a norm-less record of n components IS, by length, a
	// norm-bearing record of n-1 whose "norm" is the last component, and only the
	// layout word stood between the two readings. The header now carries the width, and
	// the length is checked against it, so a norm-less record that states its true width
	// is refused by the CHECK — there is no second reading for the word to have to
	// forbid. The word still matters for a record that states the misread's width: that
	// one passes the check, and the word is again what refuses it. Both halves are
	// asserted: the honest-width record is refused with the word set, and the
	// misread-width record is refused by the word and decoded — as the shorter, wrong
	// vector — without it.
	honest := append([]byte(nil), normless...)
	binary.BigEndian.PutUint32(honest[4:], chunkRecLayout)
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], honest); ok {
		t.Fatal("a norm-less record stating its true width was decoded; the length check is not holding")
	}

	misread := append([]byte(nil), normless...)
	binary.BigEndian.PutUint32(misread[28:], uint32(len(vec)-1)) // the width the misread would have
	if _, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], misread); ok {
		t.Fatal("a norm-less record of the misread's width was decoded with the layout word clear; the word is not holding")
	}
	binary.BigEndian.PutUint32(misread[4:], chunkRecLayout)
	cv, ok := decodeChunk(&headerArena{}, &windowArena{}, document.NewFileRef("a.md"), ord[:], misread)
	if !ok {
		t.Fatal("the ambiguity this test defends against is gone; update its premise")
	}
	if cv.Vector().Width() != len(vec)-1 {
		t.Fatalf("expected the misread to lose exactly one dimension, got width %d", cv.Vector().Width())
	}
}

// TestDecodedIsCalledOnlyByTheDecoder is the "shown to be impossible" half of the
// stored-norm integrity requirement, made mechanical.
//
// Within the program, a norm that does not describe its vector cannot be
// constructed: vector.New computes the norm from the values, both fields are
// unexported, and vector.Decoded — the one constructor that takes a norm on trust —
// is called from exactly one place, this package's decodeChunk, whose bytes come
// from encodeChunk, whose input is an EvaluationVector a producer settled. This test
// walks BOTH modules' non-test sources and fails if a second vector.Decoded call
// site appears, because a second site would be a second place the trust chain has to
// be argued.
//
// On disk, a flipped bit in the norm is exactly as undetectable as a flipped bit in
// a component was before the norm was stored — the record has no checksum, and did
// not before. The trust level of the record did not change; only its length did.
func TestDecodedIsCalledOnlyByTheDecoder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecodedIsCalledOnlyByTheDecoder")()
	root := "../../.."
	callers := []string{}
	scanned := 0
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name := info.Name()
		if info.IsDir() {
			if name == "node_modules" || name == "web" || name == "testdata" ||
				name == ".git" || name == "build" || name == "packages" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil // vendored or generated oddities are not this anchor's business
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "vector" && sel.Sel.Name == "Decoded" {
				callers = append(callers, p+": "+fset.Position(sel.Pos()).String())
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if scanned < 100 {
		t.Fatalf("scanned only %d files; the walker is broken and the anchor vacuous", scanned)
	}
	if len(callers) != 1 || !strings.Contains(callers[0], "vectorindex.go") {
		t.Fatalf("vector.Decoded must have exactly one production caller (decodeChunk); found %v", callers)
	}
}
