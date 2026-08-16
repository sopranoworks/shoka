package storage

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/stretchr/testify/require"
)

// These replace TestOnePlaceConvertsAByteOffsetToALine and
// TestTheLineIsConvertedOncePerDocument.
//
// Those pinned that a byte offset became a line in exactly ONE place, and once per
// document — because that place opened the document and counted newlines from byte zero,
// which was the last full traversal on the search path.
//
// There is no such place now. The store records each part's byte span beside its line
// span, so a position is matched to a part by comparison and located within it by
// subtraction. The successor anchors are therefore strictly stronger than their
// predecessors: not "exactly one site" but NONE, and not "one read per document" but no
// read at all.

// TestNoPlaceConvertsAByteOffsetToALine is the parser anchor's successor.
//
// The predecessor allowed the identifier `newline` in exactly one function in one file.
// This allows it nowhere: a conversion reintroduced later would look like a helpful
// little helper and would silently put a document read back on every search, which is a
// PERFORMANCE property, and those decay without a test.
//
// It is keyed on the identifier and not on os.ReadFile, deliberately. Documents are still
// read on the search path for things that genuinely need their text — chunkSnippet and
// lexicalSnippet build excerpts, SearchFiles walks for substrings — so an anchor on
// reading would be false. What must not come back is counting lines to place a candidate.
func TestNoPlaceConvertsAByteOffsetToALine(t *testing.T) {
	const banned = "newline"
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	var found []string
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, perr, name)
		scanned++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == banned {
					found = append(found, fset.Position(id.Pos()).String()+" in "+fn.Name.Name)
				}
				return true
			})
		}
	}
	require.GreaterOrEqual(t, scanned, 40,
		"the scan found %d source files under internal/storage; the walker is broken", scanned)
	require.Empty(t, found,
		"nothing may count newlines to place a candidate: a part is found by comparing byte spans, "+
			"and the document is not opened at all")
}

// TestTheResolutionOpensNoDocument is the behavioural half, and it is not an argument
// about which functions are called — it removes the documents from the working tree and
// resolves anyway.
//
// Both halves of the search's position handling survive that: the lexical half scores
// from the maintained BM25 statistics (361045d) and the resolution compares against the
// stored byte spans. If either still read the file, every assertion below would fail on
// a missing file rather than pass on a wrong number.
func TestTheResolutionOpensNoDocument(t *testing.T) {
	s, st, parts := bytePositionFixture(t)

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	for path := range parts {
		require.NoError(t, os.Remove(filepath.Join(projectPath, path)))
	}

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", textQuery(t, "beacon harbour"), hybridCandidatePool)
	require.Len(t, lexOrder, len(parts), "the lexical half scores from the index, not the tree")

	lexAt := lexicalOffsets(lexOrder)
	require.Len(t, lexAt, len(parts))

	query := []float64{1, 0, 0, 0}
	for _, h := range lexOrder {
		v := s.chunkVecsForPath(st, h.Path, queryEmbeddingFor(t, query), lexAt[h.Path])
		require.True(t, v.Resolved,
			"%s: byte %d fell in no stored span — with the file gone there is nothing else to ask",
			h.Path, lexAt[h.Path])

		want := parts[h.Path]
		require.Equal(t, want.Ordinal, v.At.Part().Ordinal(), "%s: the part containing the offset", h.Path)

		ch, ok := resolvedChunkAt(h.Path, v.At, lexAt[h.Path], s.log())
		require.True(t, ok)
		require.Equal(t, want.Ordinal, ch.Part().Ordinal())
		require.Equal(t, lexAt[h.Path]-want.StartByte, ch.Part().Offset(),
			"%s: located within the part by subtraction", h.Path)

		// The vector travels by reference from the record the resolution read, as it
		// always has — resolution carries the SAME *EvaluationVector through, so the
		// candidate and the record name one array. Checked rather than assumed: the
		// ranking's own re-emissions are covered by ranking/aliasing_test.go, and this
		// is the seam that feeds them.
		require.NotNil(t, ch.Vector())
		require.Same(t, v.At.Vector(), ch.Vector(),
			"%s: resolution must carry the record's vector, not copy it", h.Path)
		require.Same(t, &v.At.Vector().Values()[0], &ch.Vector().Values()[0],
			"%s: the candidate's vector must share the record's array, not copy it", h.Path)
	}
}

// TestEachDocumentIsReadOnceWhenItIsWritten is what the "converted once per document"
// assertion becomes: the work moved to the write, where the document is already in hand,
// and the spans a search resolves against are the ones the splitter produced from that
// one read.
//
// Asserted against the splitter's own output for the same bytes rather than against
// hand-written constants, because a second opinion about where the sections are is the
// thing the stored span exists to remove.
func TestEachDocumentIsReadOnceWhenItIsWritten(t *testing.T) {
	s, st, parts := bytePositionFixture(t)

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	for path := range parts {
		data, rerr := os.ReadFile(filepath.Join(projectPath, path))
		require.NoError(t, rerr)

		stored, ferr := st.FileChunks(path)
		require.NoError(t, ferr)
		split := chunking.SplitHeadings(string(data), 0)
		require.Len(t, stored, len(split))
		for i, c := range stored {
			span := c.Span()
			require.Equal(t, split[i].StartByte, span.StartByte, "%s chunk %d start", path, i)
			require.Equal(t, split[i].EndByte, span.EndByte, "%s chunk %d end", path, i)
			require.Equal(t, split[i].StartLine, span.StartLine, "%s chunk %d start line", path, i)
			require.Equal(t, string(data[span.StartByte:span.EndByte]),
				strings.Join(strings.Split(string(data), "\n")[span.StartLine:span.EndLine], "\n"),
				"%s chunk %d: the stored byte span is the stored line span", path, i)
		}
	}
}

// bytePositionFixture is a project whose documents all match the query, with the chunk
// records the embedder would have written for them — real spans from the real splitter —
// and returns the part each document's query terms are actually in.
func bytePositionFixture(t *testing.T) (*FSGitStorage, *vectorindex.Store, map[string]chunking.Chunk) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	const filler = "mountain paths and the long walk between them, nothing else at all"
	const terms = "the beacon was rebuilt last spring, and the harbour with it"

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon harbour": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	parts := map[string]chunking.Chunk{}
	for i := 0; i < 5; i++ {
		path := "doc" + string(rune('a'+i)) + ".md"
		where := i % 3
		body := ""
		for sec := 0; sec < 3; sec++ {
			text := filler
			if sec == where {
				text = terms
			}
			body += "# section " + string(rune('0'+sec)) + "\n\n" + text + "\n\n"
		}
		_, werr := s.Write(context.Background(), "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)

		split := chunking.SplitHeadings(body, 0)
		require.Len(t, split, 3)
		parts[path] = split[where]

		chunks := make([]document.Chunk, len(split))
		for c, ch := range split {
			v := []float64{0.1, 0, 0, 0}
			v[(c+1)%4] = 1
			chunks[c] = mustStoredChunk(t, path, ch.Ordinal, document.Span{
				StartLine: ch.StartLine,
				EndLine:   ch.EndLine,
				StartByte: ch.StartByte,
				EndByte:   ch.EndByte,
			}, v)
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.setVectorProjectReady("ns", "proj")
	return s, st, parts
}
