package storage

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestThePartitionIsNotAPropertyOfTheDocument is why a candidate's PART is not recorded
// where its LINE is (the 2026-08-18 directive §3).
//
// The line is: a document's line boundaries are a function of its bytes and of nothing
// else, so the scan that reads it when it lands can settle them once and every later
// question is a lookup. The part is not. Until 2026-09-06 SplitHeadings took the
// CONFIGURED embedder's derived byte bound, so the same bytes partitioned differently
// under different embedders; a chunk is unbounded now, and what the partition depends on
// beyond the bytes is the RULE — chunking.RuleVersion, a build condition — and, for a
// JSON or YAML document, the request width, which drives that rule's descent. And — the
// case that decides it — a document that lands before any embedder is configured has no
// width at all.
//
// The stored partition is the one the vector worker used, because the part's vector is
// what a cosine is measured against; a part recorded at land under a different rule
// would name a part that has no vector, and the resolution would find nothing there. So
// the ordinal cannot be written down when the document lands: at that moment it is not
// yet determined by anything the document contains.
func TestThePartitionIsNotAPropertyOfTheDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThePartitionIsNotAPropertyOfTheDocument")()
	// One heading whose section is long. Until RuleVersion 4 it was sub-split under a
	// small bound and not under a large one, and this asserted that; a section is one
	// chunk whatever its length now, and this asserts THAT, over the same document.
	doc := "# one\n\n" + strings.Repeat("a line of body text that goes on.\n", 400) + "\n# two\n\nshort\n"

	t.Run("the same bytes partition the same way whatever the width, and the rule is what the store records", func(t *testing.T) {
		parts := chunking.SplitHeadings(doc)
		require.Len(t, parts, 2, "heading-anchored only: one part per heading, however long")
		const at = 900
		require.Equal(t, 0, partAt(parts, at))
		// The width does not enter the Markdown partition at all; it enters the INDEXES
		// of a part, which is a different thing from which part a byte is in.
		require.Greater(t, len(chunking.Indexes(parts[0].Text, 400)), len(chunking.Indexes(parts[0].Text, 1200)),
			"a smaller width makes more indexes of the same part")
		// The rule IS a build condition, so a partition recorded at land under one rule
		// cannot be read against an index built under another.
		require.Equal(t, chunking.RuleVersion, currentBuildConditions().ChunkerVersion)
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
		// And therefore two INDEX layouts of the same part — not two partitions: since
		// RuleVersion 4 the Markdown partition is the document's and the rule's alone.
		part := chunking.SplitHeadings(doc)[0]
		require.NotEqual(t, chunking.Indexes(part.Text, resting), chunking.Indexes(part.Text, stated),
			"and therefore two index layouts of the same part")
	})

	t.Run("a structured document's partition depends on the width, through the descent", func(t *testing.T) {
		// A YAML element wider than the width descends to its children; a Markdown
		// section never does. So for a .yaml the request width IS in the partition —
		// which is one more reason the part cannot be recorded at land, when no width
		// is configured.
		var y strings.Builder
		y.WriteString("server:\n")
		for i := 0; i < 30; i++ {
			y.WriteString("  key" + strings.Repeat("x", i%5) + ": \"a string value of some length, number " + strings.Repeat("v", i%7) + "\"\n")
		}
		doc := y.String()
		wide := chunking.Split("s.yaml", doc, 1<<20)
		narrow := chunking.Split("s.yaml", doc, 200)
		require.Len(t, wide, 1, "at a width the element fits, it is one chunk")
		require.Greater(t, len(narrow), 1, "at a width it exceeds, its children are the chunks")
		require.NotEqual(t, partAt(wide, 300), partAt(narrow, 300), "the same byte is in different-numbered parts under the two widths")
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
