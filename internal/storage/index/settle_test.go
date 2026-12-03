package index

import (
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Writes run while the corpus is recounted, to documents the count has read and to ones it has
// not reached. The counters it writes are what the documents hold when it ends, and a counter
// that had diverged before is repaired.
func TestSettle_CountsWhatWritesDidWhileItCounted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSettle_CountsWhatWritesDidWhileItCounted")()
	idx, err := Create(tmpIndexPath(t), "ns", "proj", testOrderLen)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	const docs = 2*recountPerTurn + 10
	name := func(i int) string { return fmt.Sprintf("f%05d.md", i) }
	held := map[string]int{} // each document's length
	put := func(p string, dl int) {
		t.Helper()
		if err := idx.PutRecord(p, IndexRecord{Etag: p}, LexDoc{DL: dl}); err != nil {
			t.Fatal(err)
		}
		held[p] = dl
	}
	remove := func(p string) {
		t.Helper()
		if err := idx.DeleteRecord(p); err != nil {
			t.Fatal(err)
		}
		delete(held, p)
	}
	for i := range docs {
		put(name(i), 10)
	}
	if err := idx.SetMeta(MetaLexTotalDL, "999999"); err != nil { // a diverged counter
		t.Fatal(err)
	}

	counted := 0
	if err := idx.Settle("head", func() {
		counted++
		if counted != 1 { // the first turn has been counted, and no more
			return
		}
		put(name(0), 117)             // counted: rewritten
		remove(name(1))               // counted: gone
		put("a-new.md", 3)            // before the cursor: new
		put(name(docs-1), 23)         // not reached: rewritten
		remove(name(docs - 2))        // not reached: gone
		put("zz-new.md", 5)           // beyond everything: new
		put(name(recountPerTurn), 31) // the first one not reached
	}); err != nil {
		t.Fatal(err)
	}

	total := 0
	for _, dl := range held {
		total += dl
	}
	got, err := idx.LexCorpus()
	if err != nil {
		t.Fatal(err)
	}
	if got != (LexCorpus{N: len(held), TotalDL: total}) {
		t.Fatalf("LexCorpus = %+v, want n=%d total=%d", got, len(held), total)
	}
	if c, _ := idx.LastIndexedCommit(); c != "head" {
		t.Fatalf("LastIndexedCommit = %q", c)
	}
	if len(idx.recounts) != 0 {
		t.Fatalf("a recount stayed registered")
	}
}
