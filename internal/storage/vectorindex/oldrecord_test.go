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

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// storedChunk builds the document.Chunk a record round-trips through, for fixtures.
func storedChunk(t *testing.T, path string, ordinal int, span document.Span, vals []float64) document.Chunk {
	t.Helper()
	ev, err := vector.New(vals)
	if err != nil {
		t.Fatalf("fixture vector: %v", err)
	}
	ch, err := document.NewStoredChunk(document.NewFileRef(path), ordinal, span, ev, "")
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

	if _, ok := decodeChunk(&headerArena{}, document.NewFileRef("a.md"), ord[:], old); ok {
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
	want := storedChunk(t, "a.md", 7, document.Span{StartLine: 3, EndLine: 9, StartByte: 40, EndByte: 130}, vec)
	fresh, ok := decodeChunk(&headerArena{}, document.NewFileRef("a.md"), ord[:], encodeChunk(want))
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
	buf := make([]byte, chunkRecHeader+len(vec)*8)
	binary.BigEndian.PutUint32(buf[0:], chunkRecMagic)
	// buf[4:8] left zero: the reserved word before it became the layout revision.
	binary.BigEndian.PutUint32(buf[8:], uint32(startLine))
	binary.BigEndian.PutUint32(buf[12:], uint32(endLine))
	binary.BigEndian.PutUint32(buf[16:], uint32(startByte))
	binary.BigEndian.PutUint32(buf[20:], uint32(endByte))
	for i, f := range vec {
		binary.LittleEndian.PutUint64(buf[chunkRecHeader+i*8:], math.Float64bits(f))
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
	vec := []float64{0.5, -0.25, 0.125, 1}
	normless := normlessEncodeChunk(3, 9, 40, 130, vec)

	var ord [4]byte
	binary.BigEndian.PutUint32(ord[:], 7)

	if _, ok := decodeChunk(&headerArena{}, document.NewFileRef("a.md"), ord[:], normless); ok {
		t.Fatal("a norm-less record was decoded; it must be refused")
	}

	// The misread being prevented: by length alone this record IS a valid
	// norm-bearing record of one fewer dimension, whose "norm" would be the last
	// component. Assert the ambiguity is real, so the layout word is provably the
	// only thing standing between the two readings.
	if (len(normless)-chunkRecHeader)%8 != 0 || (len(normless)-chunkRecHeader)/8-1 != len(vec)-1 {
		t.Fatal("the premise has changed: the norm-less record no longer parses as a shorter norm-bearing one by length")
	}

	// And the same bytes with the layout word set ARE decoded — as the shorter,
	// wrong vector — which is exactly the silent misread the word exists to prevent.
	misread := append([]byte(nil), normless...)
	binary.BigEndian.PutUint32(misread[4:], chunkRecLayout)
	cv, ok := decodeChunk(&headerArena{}, document.NewFileRef("a.md"), ord[:], misread)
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
