package index

import (
	"path/filepath"
	"testing"
)

func lexIndex(t *testing.T) *Index {
	t.Helper()
	idx, err := Create(filepath.Join(t.TempDir(), "i.db"), "ns", "proj")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

func doc(dl int, terms ...string) LexDoc {
	ld := LexDoc{DL: dl}
	for i, t := range terms {
		ld.Terms = append(ld.Terms, LexTerm{Term: t, Count: i + 1, Line: i * 10})
	}
	return ld
}

func df(t *testing.T, idx *Index, term string) int {
	t.Helper()
	got, err := idx.LexPostings([]string{term})
	if err != nil {
		t.Fatalf("postings: %v", err)
	}
	return len(got[term])
}

// TestDocumentFrequencyIsTheSizeOfThePostingRange is the property the whole design rests
// on: df is never stored, so it cannot disagree with the postings. Everything below
// asserts it by asking for the postings.
func TestDocumentFrequencyIsTheSizeOfThePostingRange(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp"), LineIndex{}); err != nil {
		t.Fatalf("put a: %v", err)
	}
	if err := idx.PutRecord("b.md", IndexRecord{Etag: "1"}, doc(20, "beacon"), LineIndex{}); err != nil {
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
	ps, err := idx.LexPostings([]string{"beacon"})
	if err != nil {
		t.Fatalf("postings: %v", err)
	}
	for _, p := range ps["beacon"] {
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
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp"), LineIndex{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "2"}, doc(7, "beacon"), LineIndex{}); err != nil {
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
	if err := idx.PutRecord("a.md", IndexRecord{Etag: "1"}, doc(10, "beacon", "lamp"), LineIndex{}); err != nil {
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
	if err := idx.PutRecord("stale.md", IndexRecord{Etag: "1"}, doc(99, "ghost"), LineIndex{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	err := idx.ReplaceAll(
		map[string]IndexRecord{"real.md": {Etag: "2"}},
		map[string]LexDoc{"real.md": doc(5, "beacon")},
		nil,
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
		map[string]IndexRecord{"a.md": {Etag: "1", Bigrams: []string{"ab"}}}, nil, nil, "head"); err != nil {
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
