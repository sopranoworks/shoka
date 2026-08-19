package index

import (
	"fmt"
	"iter"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// testOrderLen is the ordering-key width these tests open an index with. It is EIGHT and
// production's is fourteen (recency.KeyLen), deliberately: this package does not derive
// an ordering key, does not know what one means, and does not declare how wide one is —
// it is told, per handle. A test that can pick its own width is what "the index still
// knows nothing" looks like from the inside.
const testOrderLen = 8

func lexIndex(t *testing.T) *Index {
	t.Helper()
	idx, err := Create(filepath.Join(t.TempDir(), "i.db"), "ns", "proj", testOrderLen)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

func doc(dl int, terms ...string) LexDoc {
	return dated("99999999", dl, terms...)
}

// dated is doc with an explicit ordering key, for the tests whose subject is the order a
// term's documents arrive in. The key is opaque here — this package neither derives nor
// interprets it — so a test that wants "newer" writes a smaller one.
func dated(order string, dl int, terms ...string) LexDoc {
	ld := LexDoc{DL: dl, Order: order}
	for i, t := range terms {
		ld.Terms = append(ld.Terms, LexTerm{Term: t, Count: i + 1, Line: i * 10})
	}
	return ld
}

func df(t *testing.T, idx *Index, term string) int {
	t.Helper()
	got, err := idx.LexDF([]string{term})
	if err != nil {
		t.Fatalf("df: %v", err)
	}
	return got[term]
}

// postingsOf drains a term's stream, for the tests that want the whole range.
func postingsOf(idx *Index, term string) []LexPosting {
	var out []LexPosting
	for p := range idx.LexStream(term, "", "") {
		out = append(out, p)
	}
	return out
}

// TestDocumentFrequencyIsTheSizeOfThePostingRange is the property the whole design rests
// on: df is never stored, so it cannot disagree with the postings. Everything below
// asserts it by asking for the postings.
func TestDocumentFrequencyIsTheSizeOfThePostingRange(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp")); err != nil {
		t.Fatalf("put a: %v", err)
	}
	if err := idx.PutRecord("b.md", IndexRecord{Etag: "1"}, doc(20, "beacon")); err != nil {
		t.Fatalf("put b: %v", err)
	}

	if got := df(t, idx, "beacon"); got != 2 {
		t.Fatalf("df(beacon) = %d, want 2", got)
	}
	if got := df(t, idx, "lamp"); got != 1 {
		t.Fatalf("df(lamp) = %d, want 1", got)
	}
	if got := df(t, idx, "absent"); got != 0 {
		t.Fatalf("df(absent) = %d, want 0", got)
	}

	c, err := idx.LexCorpus()
	if err != nil {
		t.Fatalf("corpus: %v", err)
	}
	if c.N != 2 || c.TotalDL != 30 {
		t.Fatalf("corpus = %+v, want {N:2 TotalDL:30}", c)
	}

	// The posting carries the document's own length, so one range scan answers
	// everything BM25 asks about the pair.
	for _, p := range postingsOf(idx, "beacon") {
		want := 10
		if p.Path == "b.md" {
			want = 20
		}
		if p.DL != want {
			t.Fatalf("%s: dl = %d, want %d", p.Path, p.DL, want)
		}
	}
}

// TestARewriteDeletesThePostingsOfDepartedTerms is the case an append-only update gets
// wrong, at the level it is implemented: a term dropped from a document must lose its
// posting, or it goes on being findable and goes on inflating its own df.
func TestARewriteDeletesThePostingsOfDepartedTerms(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "2"}, doc(7, "beacon")); err != nil {
		t.Fatalf("rewrite: %v", err)
	}

	if got := df(t, idx, "lamp"); got != 0 {
		t.Fatalf("df(lamp) after the term left = %d, want 0", got)
	}
	if got := df(t, idx, "beacon"); got != 1 {
		t.Fatalf("df(beacon) = %d, want 1", got)
	}
	c, _ := idx.LexCorpus()
	if c.N != 1 || c.TotalDL != 7 {
		t.Fatalf("corpus = %+v, want {N:1 TotalDL:7} — a rewrite is not a new document", c)
	}
}

// TestDeleteTakesThePostingsWithIt covers the delete path and its idempotence.
func TestDeleteTakesThePostingsWithIt(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.DeleteRecord("a.md"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := idx.DeleteRecord("a.md"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if got := df(t, idx, "beacon"); got != 0 {
		t.Fatalf("df(beacon) = %d, want 0", got)
	}
	c, _ := idx.LexCorpus()
	if c.N != 0 || c.TotalDL != 0 {
		t.Fatalf("corpus = %+v, want zero — and a second delete must not drive it negative", c)
	}
}

// TestReplaceAllDropsEveryStalePosting is the repair. The sweep's rebuild is what every
// way the statistics can go stale falls back to, so it has to be a replacement and not a
// merge: a posting written by a since-corrected incremental update must not survive it.
func TestReplaceAllDropsEveryStalePosting(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("stale.md", IndexRecord{Etag: "1"}, doc(99, "ghost")); err != nil {
		t.Fatalf("put: %v", err)
	}
	err := idx.ReplaceAll(
		map[string]IndexRecord{"real.md": {Etag: "2"}},
		map[string]LexDoc{"real.md": doc(5, "beacon")},
		"commitHEAD")
	if err != nil {
		t.Fatalf("replace: %v", err)
	}

	if got := df(t, idx, "ghost"); got != 0 {
		t.Fatalf("df(ghost) = %d, want 0 — a rebuild replaces, it does not merge", got)
	}
	if got := df(t, idx, "beacon"); got != 1 {
		t.Fatalf("df(beacon) = %d, want 1", got)
	}
	c, _ := idx.LexCorpus()
	if c.N != 1 || c.TotalDL != 5 {
		t.Fatalf("corpus = %+v, want {N:1 TotalDL:5} — recomputed, not adjusted", c)
	}
}

// TestAnIndexWrittenBeforeTheStatisticsIsDistinguishable is what let the schema version
// stay where it is.
//
// An index written without the statistics holds file records and no postings. That state has
// to be tellable from a project that is genuinely empty, or the repair sweep either
// rebuilds every empty project forever or never rebuilds the ones that need it. The two
// reads that tell them apart are asserted here; storage.lexStatisticsMissing is the
// caller.
func TestAnIndexWrittenBeforeTheStatisticsIsDistinguishable(t *testing.T) {
	empty := lexIndex(t)
	c, err := empty.LexCorpus()
	if err != nil {
		t.Fatalf("corpus: %v", err)
	}
	n, err := empty.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if c.N != 0 || n != 0 {
		t.Fatalf("a fresh index reads {corpus:%d records:%d}, want both 0", c.N, n)
	}

	// The old shape: file records present, no statistics beside them at all.
	old := lexIndex(t)
	if err := old.ReplaceAll(
		map[string]IndexRecord{"a.md": {Etag: "1", Bigrams: []string{"ab"}}}, nil, "head"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	c, err = old.LexCorpus()
	if err != nil {
		t.Fatalf("corpus: %v", err)
	}
	n, err = old.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("records = %d, want 1; the fixture proves nothing", n)
	}
	if c.N != 0 {
		t.Fatalf("corpus N = %d, want 0 — records without statistics is the state to detect", c.N)
	}
	if got := df(t, old, "anything"); got != 0 {
		t.Fatalf("df = %d over an index with no postings, want 0", got)
	}
}

// TestATermsDocumentsArriveInOrderingKeyOrder pins, at the layer that holds the property,
// that the stream's order is the KEY's, not the path's, and nothing sorts.
//
// The keys here are opaque eight-byte strings — this package derives none and interprets
// none — so the fixture writes them directly, smallest meaning "arrives first". Written in
// path order and in a scrambled key order, so a stream that fell back to the path fails.
func TestATermsDocumentsArriveInOrderingKeyOrder(t *testing.T) {
	idx := lexIndex(t)
	// path order:  a.md  b.md  c.md  d.md
	// key order:   c.md  a.md  d.md  b.md
	for _, w := range []struct{ path, order string }{
		{"a.md", "20000000"},
		{"b.md", "40000000"},
		{"c.md", "10000000"},
		{"d.md", "30000000"},
	} {
		if err := idx.PutRecord(w.path, IndexRecord{Etag: "1"}, dated(w.order, 10, "beacon")); err != nil {
			t.Fatalf("put %s: %v", w.path, err)
		}
	}

	var got []string
	for p := range idx.LexStream("beacon", "", "") {
		got = append(got, p.Path)
	}
	want := []string{"c.md", "a.md", "d.md", "b.md"}
	if len(got) != len(want) {
		t.Fatalf("stream = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stream = %v, want %v — the key decides, not the path", got, want)
		}
	}

	// And the path comes back whole: the ordering key sits in front of it in the key
	// and must not leak into it.
	if got := idx.LexPostingsAt([]string{"beacon"}, "10000000", "c.md"); got["beacon"].Path != "c.md" || got["beacon"].DL != 10 {
		t.Fatalf("point lookup = %+v", got)
	}
	if got := idx.LexPostingsAt([]string{"beacon"}, "99999999", "c.md"); len(got) != 0 {
		t.Fatalf("a lookup under the wrong ordering key must find nothing: %+v", got)
	}
}

// TestAStreamStopsWhereTheConsumerStops. The source is never told how many are wanted;
// what decides is the consumer letting go, and what is decoded is what was pulled.
func TestAStreamStopsWhereTheConsumerStops(t *testing.T) {
	idx := lexIndex(t)
	for i := 0; i < 50; i++ {
		path := string(rune('a'+i/26)) + string(rune('a'+i%26)) + ".md"
		if err := idx.PutRecord(path, IndexRecord{Etag: "1"}, dated("50000000", 10, "everywhere")); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	if got := df(t, idx, "everywhere"); got != 50 {
		t.Fatalf("df = %d, want 50", got)
	}

	pulled := 0
	for range idx.LexStream("everywhere", "", "") {
		pulled++
		if pulled == 7 {
			break
		}
	}
	if pulled != 7 {
		t.Fatalf("pulled %d, want 7 — the stream yields until the consumer stops", pulled)
	}
}

// TestARewriteMovesEveryPostingWhenTheOrderChanges. The ordering key is part of the key,
// so a document whose key changed has its postings somewhere else — and the old ones must
// go, or the term's range holds it twice and df counts it twice.
func TestARewriteMovesEveryPostingWhenTheOrderChanges(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, dated("50000000", 10, "beacon")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "2"}, dated("10000000", 12, "beacon")); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if got := df(t, idx, "beacon"); got != 1 {
		t.Fatalf("df = %d, want 1 — the posting moved, it was not duplicated", got)
	}
	ps := postingsOf(idx, "beacon")
	if len(ps) != 1 || ps[0].Path != "a.md" || ps[0].DL != 12 {
		t.Fatalf("postings = %+v", ps)
	}
	if got := idx.LexPostingsAt([]string{"beacon"}, "50000000", "a.md"); len(got) != 0 {
		t.Fatalf("the posting under the old ordering key must be gone: %+v", got)
	}
}

// TestTheKeyRangeBoundsWhatIsWalked is the other half of the ordering key: it does not
// only decide the ORDER, it decides WHERE A WALK STARTS AND ENDS.
//
// A consumer that wants one slice of a term's range passes the two keys that bound it,
// and the cursor seeks to the first and stops at the last — so the postings outside are
// not reached and not decoded. The bounds are opaque bytes here: this package neither
// derives them nor knows they came from a date.
func TestTheKeyRangeBoundsWhatIsWalked(t *testing.T) {
	idx := lexIndex(t)

	// Five documents at five ordering keys, ascending — which is the order a cursor
	// walks them in and therefore the order they are yielded in.
	keys := []string{"10000000", "20000000", "30000000", "40000000", "50000000"}
	for i, k := range keys {
		if err := idx.PutRecord(fmt.Sprintf("d%d.md", i), IndexRecord{Etag: "1"}, dated(k, 4, "beacon")); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}

	all := postingPaths(idx.LexStream("beacon", "", ""))
	require.Equal(t, []string{"d0.md", "d1.md", "d2.md", "d3.md", "d4.md"}, all)

	require.Equal(t, []string{"d1.md", "d2.md", "d3.md"},
		postingPaths(idx.LexStream("beacon", "20000000", "40000000")),
		"the walk starts at lo and ends at hi, both inclusive")
	require.Equal(t, []string{"d0.md", "d1.md"},
		postingPaths(idx.LexStream("beacon", "", "20000000")),
		"an open lower end starts at the term's first posting")
	require.Equal(t, []string{"d3.md", "d4.md"},
		postingPaths(idx.LexStream("beacon", "40000000", "")),
		"an open upper end runs to the term's last")
	require.Empty(t, postingPaths(idx.LexStream("beacon", "60000000", "70000000")),
		"a range past every posting yields nothing")
}

func postingPaths(seq iter.Seq[LexPosting]) []string {
	var out []string
	for p := range seq {
		out = append(out, p.Path)
	}
	return out
}
