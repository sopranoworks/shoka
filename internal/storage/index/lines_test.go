package index

import (
	"reflect"
	"testing"
)

// TestLinesAtNamesTheLineFromTheStoredBoundaries pins the answer a search gets: the line
// containing a byte offset, taken from what the write-side scan recorded, and only when
// the boundaries describe the bytes the asker read.
func TestLinesAtNamesTheLineFromTheStoredBoundaries(t *testing.T) {
	idx := lexIndex(t)
	// "ab\ncd\n\nef" — lines begin at 0, 3, 6, 7.
	if err := idx.PutRecord("doc.md", IndexRecord{Etag: "e"}, LexDoc{},
		LineIndex{Etag: "e", Starts: []int{0, 3, 6, 7}}); err != nil {
		t.Fatalf("put: %v", err)
	}

	offsets := []int{0, 1, 2, 3, 5, 6, 7, 8, 9999, -1}
	want := []int{0, 0, 0, 1, 1, 2, 3, 3, 3, 0} // -1 is the absence of a position
	qs := make([]LineQuery, len(offsets))
	for i, off := range offsets {
		qs[i] = LineQuery{Path: "doc.md", Etag: "e", Offset: off}
	}
	got := idx.LinesAt(qs)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LinesAt over %v = %v, want %v", offsets, got, want)
	}
}

// TestLinesAtAnswersOnlyForTheseBytes: stale is not a smaller error than missing. Both
// answer 0, and an entry stored without an etag can never authorise a position.
func TestLinesAtAnswersOnlyForTheseBytes(t *testing.T) {
	idx := lexIndex(t)
	if err := idx.PutRecord("doc.md", IndexRecord{Etag: "e"}, LexDoc{},
		LineIndex{Etag: "e", Starts: []int{0, 3, 6, 7}}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.PutRecord("nolabel.md", IndexRecord{Etag: "x"}, LexDoc{},
		LineIndex{Starts: []int{0, 3, 6, 7}}); err != nil {
		t.Fatalf("put: %v", err)
	}

	got := idx.LinesAt([]LineQuery{
		{Path: "doc.md", Etag: "e", Offset: 7},     // these bytes
		{Path: "doc.md", Etag: "other", Offset: 7}, // other bytes
		{Path: "absent.md", Etag: "e", Offset: 7},  // no document
		{Path: "nolabel.md", Etag: "", Offset: 7},  // boundaries with no etag
	})
	want := []int{3, 0, 0, 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LinesAt = %v, want %v", got, want)
	}

	if got := idx.LinesAt(nil); len(got) != 0 {
		t.Errorf("LinesAt(nil) = %v, want an empty answer", got)
	}
}

// TestLinesRoundTripThroughTheStore is the storage half: written in the record's
// transaction, read back over a REOPENED store, and the deltas decode to the same
// ascending offsets.
func TestLinesRoundTripThroughTheStore(t *testing.T) {
	p := tmpIndexPath(t)
	idx, err := Create(p, "ns", "proj")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	starts := []int{0, 8, 9, 21, 4096}
	if err := idx.PutRecord("doc.md", IndexRecord{Etag: "e"},
		LexDoc{DL: 3, Terms: []LexTerm{{Term: "beacon", Count: 1, Line: 2}}},
		LineIndex{Etag: "e", Starts: starts}); err != nil {
		t.Fatalf("PutRecord: %v", err)
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	li, err := reopened.Lines("doc.md")
	if err != nil {
		t.Fatalf("Lines: %v", err)
	}
	if li.Etag != "e" || !reflect.DeepEqual(li.Starts, starts) {
		t.Fatalf("Lines = %+v, want etag e and %v", li, starts)
	}
	// An untouched path is the zero value and not an error: absent, undecodable and
	// never-seen are one answer to the caller.
	if li, err := reopened.Lines("absent.md"); err != nil || len(li.Starts) != 0 {
		t.Errorf("Lines(absent) = %+v, %v; want the zero value and no error", li, err)
	}
}

// TestLinesGoWithTheDocument: a deleted path keeps no boundaries, and a wholesale rebuild
// replaces rather than merges them — the same two properties the postings have, for the
// same reason (they describe bytes that are gone).
func TestLinesGoWithTheDocument(t *testing.T) {
	idx := lexIndex(t)
	li := LineIndex{Etag: "1", Starts: []int{0, 5}}
	if err := idx.PutRecord("gone.md", IndexRecord{Etag: "1"}, LexDoc{}, li); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.DeleteRecord("gone.md"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ := idx.Lines("gone.md"); len(got.Starts) != 0 {
		t.Errorf("a deleted document kept its line boundaries: %+v", got)
	}

	if err := idx.PutRecord("stale.md", IndexRecord{Etag: "1"}, LexDoc{}, li); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := idx.ReplaceAll(
		map[string]IndexRecord{"real.md": {Etag: "2"}},
		nil,
		map[string]LineIndex{"real.md": {Etag: "2", Starts: []int{0, 3}}},
		"head"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got, _ := idx.Lines("stale.md"); len(got.Starts) != 0 {
		t.Errorf("a rebuild merged instead of replacing: %+v", got)
	}
	if got, _ := idx.Lines("real.md"); !reflect.DeepEqual(got.Starts, []int{0, 3}) {
		t.Errorf("the rebuilt document's boundaries = %+v", got)
	}
}
