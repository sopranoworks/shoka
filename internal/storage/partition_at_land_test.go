package storage

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/require"
)

// TestThePartitionIsNotAPropertyOfTheDocument is why a candidate's PART is not recorded
// where its LINE is (the 2026-08-18 directive §3).
//
// The line is: a document's line boundaries are a function of its bytes and of nothing
// else, so the scan that reads it when it lands can settle them once and every later
// question is a lookup. The part is not. SplitHeadings takes the CONFIGURED embedder's
// derived byte bound, so the same bytes partition differently under different embedders,
// and — the case that decides it — a document that lands before any embedder is
// configured has no bound at all.
//
// The stored partition is the one the vector worker used, because the part's vector is
// what a cosine is measured against; a part recorded at land under a different bound
// would name a part that has no vector, and the resolution would find nothing there. So
// the ordinal cannot be written down when the document lands: at that moment it is not
// yet determined by anything the document contains.
func TestThePartitionIsNotAPropertyOfTheDocument(t *testing.T) {
	// One heading whose section is long enough to be sub-split under a small bound
	// and not under a large one. The body has no blank lines, because a blank line is
	// a break subSplit takes whatever the bound is — it is the bound that has to be
	// the only thing varying.
	doc := "# one\n\n" + strings.Repeat("a line of body text that goes on.\n", 400) + "\n# two\n\nshort\n"

	t.Run("the same bytes partition differently under different bounds", func(t *testing.T) {
		unbounded := chunking.SplitHeadings(doc, 0)
		small := chunking.SplitHeadings(doc, 400)
		large := chunking.SplitHeadings(doc, 1200)

		require.Len(t, unbounded, 2, "heading-anchored only: one part per heading")
		require.Greater(t, len(small), len(large), "a smaller bound sub-splits more")
		require.Greater(t, len(large), len(unbounded), "and both sub-split more than none")

		// Not merely a different count: the part a given position falls in has a
		// different ordinal, which is what a candidate would have named.
		const at = 900
		require.Equal(t, 0, partAt(unbounded, at))
		require.NotEqual(t, partAt(small, at), partAt(large, at),
			"the same byte is in different-numbered parts under the two bounds")
	})

	t.Run("the bound is the configured embedder's, and differs between embedders", func(t *testing.T) {
		// Until 2026-09-06 this compared a managed API's published figure with a local
		// runtime's, and the two differed because the local one fell to a conservative
		// constant. The constant is gone: a runtime that answers nothing rests at the
		// resting width, which IS the published table's widest figure, so those two now
		// coincide — and what makes bounds differ between embedders is what each
		// ANSWERS. The operator's rung is the answer that needs no endpoint to give.
		resting := deriveMaxBytes(&VectorIndexConfig{Model: "nomic-embed-text", EndpointKind: "local"})
		stated := deriveMaxBytes(&VectorIndexConfig{Model: "nomic-embed-text", EndpointKind: "local", MaxInputTokens: 512})
		require.Equal(t, llm.RestingInputTokens(), resting, "a runtime that answered nothing rests at the resting width")
		require.NotEqual(t, resting, stated,
			"two embedders, two bounds, from vectorbuild.go's deriveMaxBytes")
		require.NotEqual(t, chunking.SplitHeadings(doc, resting), chunking.SplitHeadings(doc, stated),
			"and therefore two partitions of the same document")
	})

	t.Run("a document that lands with no embedder configured has no bound", func(t *testing.T) {
		s, _ := newStore(t, Options{})
		require.NoError(t, s.CreateProject("ns", "proj"))
		nsWrite(t, s, "ns", "proj", "doc.md", doc)
		require.Zero(t, s.vectorMaxBytes(),
			"the write path has no bound to partition by; the line it records needs none")
	})
}

// partAt returns the ordinal of the chunk containing byte offset at.
func partAt(chunks []chunking.Chunk, at int) int {
	for _, c := range chunks {
		if at >= c.StartByte && at < c.EndByte {
			return c.Ordinal
		}
	}
	return -1
}
