package storage

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// mustStoredChunk builds the document.Chunk a store fixture puts, from the pieces the
// old ChunkVec literals spelled out. The norm is settled here, by vector.New, exactly
// as the embedder settles it in production — so what the fixture stores is what the
// write path would have stored.
func mustStoredChunk(t testing.TB, path string, ordinal int, span document.Span, vals []float64) document.Chunk {
	t.Helper()
	ev, err := vector.New(vals)
	if err != nil {
		t.Fatalf("fixture vector for %s[%d]: %v", path, ordinal, err)
	}
	// One window over the whole part — the store's ordinary shape, whose length the
	// encoder records from the splitter. A fixture that gives a byte span gets the window
	// that covers it; one that gives none gets a window of no length, which is a record
	// the store never writes and an excerpt of nothing.
	ch, err := document.NewStoredChunk(document.NewFileRef(path), ordinal, span,
		[]document.Window{{Length: max(span.EndByte-span.StartByte, 0), Vec: ev}}, "", false)
	if err != nil {
		t.Fatalf("fixture chunk for %s[%d]: %v", path, ordinal, err)
	}
	return ch
}

// wideSpan is a span covering the whole of any small fixture document, for tests
// whose containment answer should always be "part 0".
func wideSpan() document.Span {
	return document.Span{StartLine: 0, EndLine: 1, StartByte: 0, EndByte: 1 << 20}
}
