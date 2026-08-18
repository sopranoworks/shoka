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
	"github.com/sopranoworks/shoka/internal/storage/index"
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

// TestNoPlaceConvertsAByteOffsetToALine is the parser anchor, restated.
//
// # What it asserted before, and why that was not an anchor
//
// It allowed the identifier `newline` nowhere in internal/storage. That is a check on a
// NAME, and the operation it exists to forbid does not need that name: makeSnippet held
//
//	line := strings.Count(content[:bidx], "\n")
//
// on the search path for the whole life of the anchor, and the anchor was green. Moving
// the same count into a helper called lineOf left it green too. The prohibition it
// carries has not changed; its premise has, from a word to the operation.
//
// # What it asserts now
//
// A line is made in ONE place, and that place is the write-side scan, which walks a
// document once when it lands and records where its lines begin. No function in
// internal/storage may
//
//   - count newlines — Count(…, "\n") — or take the length of a newline Split, which is
//     the same count spelled differently; or
//   - advance anything under a newline comparison, which is the count written by hand.
//
// The second rule is the one that needs an exception, and lexicalScan is it: that IS the
// write-side scan, and the exception is the anchor's subject rather than a hole in it. It
// never receives a byte offset — it is handed a document's text — so the test's name stays
// literally true of it.
//
// # What it does not catch
//
// A conversion could still be written as a loop over a slice with a switch instead of an
// if, or by a helper in another package. Syntax anchors are floors. The ceiling is
// behavioural and is TestTheWalkNamesItsLineFromTheRecord, which poisons the recorded line
// boundaries and requires the walk to report the poisoned line: anything that counted for
// itself would report the true one and fail.
func TestNoPlaceConvertsAByteOffsetToALine(t *testing.T) {
	// The single function permitted to advance a position under a newline comparison.
	const makesTheLines = "lexicalScan"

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
			flag := func(n ast.Node, what string) {
				found = append(found, fset.Position(n.Pos()).String()+" in "+fn.Name.Name+": "+what)
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					switch calleeName(node) {
					case "Count":
						if mentionsNewline(node.Args...) {
							flag(node, "counts newlines")
						}
					case "len":
						if len(node.Args) != 1 {
							return true
						}
						inner, ok := node.Args[0].(*ast.CallExpr)
						if ok && strings.HasPrefix(calleeName(inner), "Split") && mentionsNewline(inner.Args...) {
							flag(node, "counts the pieces of a newline split")
						}
					}
				case *ast.IfStmt:
					if fn.Name.Name == makesTheLines || !mentionsNewline(node.Cond) {
						return true
					}
					for _, stmt := range node.Body.List {
						switch stmt.(type) {
						case *ast.IncDecStmt, *ast.AssignStmt:
							flag(stmt, "advances a position under a newline comparison")
						}
					}
				}
				return true
			})
		}
	}

	require.GreaterOrEqual(t, scanned, 40,
		"the scan found %d source files under internal/storage; the walker is broken", scanned)
	require.Empty(t, found,
		"a line is made where a document lands, in "+makesTheLines+", and nowhere else: "+
			"a search names a line by looking up a byte position in what that scan recorded, "+
			"and counts nothing")
}

// calleeName returns the called function's own name — Count for both strings.Count and
// bytes.Count — so the rule is about the operation and not about which package spells it.
func calleeName(c *ast.CallExpr) string {
	switch fun := c.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// mentionsNewline reports whether a newline literal occurs anywhere in exprs, at any
// depth: []byte("\n") and '\n' are the same argument as "\n" for this purpose.
func mentionsNewline(exprs ...ast.Expr) bool {
	for _, e := range exprs {
		hit := false
		ast.Inspect(e, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if ok && (lit.Kind == token.STRING || lit.Kind == token.CHAR) &&
				(lit.Value == `"\n"` || lit.Value == `'\n'`) {
				hit = true
			}
			return !hit
		})
		if hit {
			return true
		}
	}
	return false
}

// TestTheResolutionOpensNoDocument is the behavioural half, and it is not an argument
// about which functions are called — it removes the documents from the working tree and
// resolves anyway.
//
// Both halves of the search's position handling survive that: the lexical half scores
// from the maintained BM25 statistics (361045d) and the resolution compares the position
// against the stored line spans. If either still read the file, every assertion below
// would fail on a missing file rather than pass on a wrong number.
func TestTheResolutionOpensNoDocument(t *testing.T) {
	s, st, parts := bytePositionFixture(t)

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	for path := range parts {
		require.NoError(t, os.Remove(filepath.Join(projectPath, path)))
	}

	lexHalf := termsOf(t, s, "ns", "proj", "beacon harbour")
	require.Equal(t, len(parts), lexHalf.Len(), "the term derivation scores from the index, not the tree")

	query := []float64{1, 0, 0, 0}
	for cd := range lexHalf.All() {
		pos := cd.Chunk()
		v := s.chunkVecsForPath(st, cd.Key(), queryEmbeddingFor(t, query), pos)
		require.True(t, v.Resolved,
			"%s: line %d fell in no stored span — with the file gone there is nothing else to ask",
			cd.Key(), pos.Span().StartLine)

		want := parts[cd.Key()]
		require.Equal(t, want.Ordinal, v.At.Part().Ordinal(), "%s: the part containing the position", cd.Key())

		ch := v.At
		require.NotEmpty(t, ch.Key(), "%s: the containing part names its document", cd.Key())
		require.True(t, ch.Resolved(), "%s: and it names a part", cd.Key())
		require.Equal(t, want.Ordinal, ch.Part().Ordinal())
		require.Equal(t, want.StartLine, ch.Span().StartLine,
			"%s: and the resolved chunk's position is that part's own start", cd.Key())

		// The vector travels by reference from the record the resolution read, as it
		// always has — resolution carries the SAME *EvaluationVector through, so the
		// candidate and the record name one array. Checked rather than assumed: the
		// path's own re-emissions are covered by search/aliasing_test.go, and this is
		// the seam that feeds them.
		require.NotNil(t, ch.Vector())
		require.Same(t, v.At.Vector(), ch.Vector(),
			"%s: resolution must carry the record's vector, not copy it", cd.Key())
		require.Same(t, &v.At.Vector().Values()[0], &ch.Vector().Values()[0],
			"%s: the candidate's vector must share the record's array, not copy it", cd.Key())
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

// TestTheWalkNamesItsLineFromTheRecord is the behavioural half of the anchor above, and
// it is not an argument about which functions are called: it POISONS the recorded line
// boundaries and requires the walk to report the poisoned line.
//
// A walk that counted for itself would report the true one — line 4 here — and fail. So
// this holds for any implementation, including one that spells the count in a way the
// parser anchor cannot see.
func TestTheWalkNamesItsLineFromTheRecord(t *testing.T) {
	const body = "# title\n\nfiller line\nanother filler\nthe beacon was rebuilt\nand more filler\n"

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	nsWrite(t, s, "ns", "proj", "doc.md", body)

	// Where the query actually is, so the poisoned answer cannot coincide with it.
	require.Equal(t, 4, strings.Count(body[:strings.Index(body, "beacon")], "\n"),
		"the fixture's own arithmetic: the match is on line 4")

	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	rec, found, err := ix.GetRecord("doc.md")
	require.NoError(t, err)
	require.True(t, found, "the write recorded the file")
	lines, err := ix.Lines("doc.md")
	require.NoError(t, err)
	require.Equal(t, []int{0, 8, 9, 21, 36, 59, 75}, lines.Starts,
		"the write-side scan recorded where every line begins, in bytes")
	require.Equal(t, rec.Etag, lines.Etag, "and recorded them against the bytes it read")

	lex, _ := lexicalDoc("doc.md", []byte(body))
	// Every byte from 1 on is now "line 1", against the same etag — so the record is
	// still authoritative for these bytes and the walk has no reason to distrust it.
	lines.Starts = []int{0, 1}
	require.NoError(t, ix.PutRecord("doc.md", rec, lex, lines))

	res, err := s.SearchFiles("ns", "proj", textQuery(t, "beacon"), "content")
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Contains(t, res[0].Snippet, "beacon", "the match itself is unaffected")
	require.Equal(t, 1, res[0].Offset,
		"the walk reports the line the record names; anything that counted would say 4")
}

// TestASubstringMatchWithNoUsableRecordIsStillReturned is the other half of the same
// seam: the exact path requires no index, and does not acquire one here.
//
// Three ways the record cannot answer — absent, written for other bytes, and present but
// pre-dating line starts — and in all three the document is still found, the snippet is
// still the match's own text, and the position reported is 0. That is the absence of a
// position, the same one a filename-only match reports; it is not a claim about line 0.
func TestASubstringMatchWithNoUsableRecordIsStillReturned(t *testing.T) {
	const body = "# title\n\nfiller line\nanother filler\nthe beacon was rebuilt\n"

	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, s *FSGitStorage, projectPath string)
	}{
		{"nothing recorded at all", func(t *testing.T, s *FSGitStorage, _ string) {
			require.NoError(t, s.indexForRead("ns", "proj").DeleteRecord("doc.md"))
		}},
		{"boundaries of other bytes", func(t *testing.T, s *FSGitStorage, projectPath string) {
			// The file changes without the write path: the stored boundaries are now
			// a document that no longer exists, and the etag beside them says so.
			require.NoError(t, os.WriteFile(filepath.Join(projectPath, "doc.md"),
				[]byte("# title\n\n"+body), 0o644))
		}},
		{"an index written before boundaries existed", func(t *testing.T, s *FSGitStorage, _ string) {
			ix := s.indexForRead("ns", "proj")
			rec, _, err := ix.GetRecord("doc.md")
			require.NoError(t, err)
			lex, _ := lexicalDoc("doc.md", []byte(body))
			require.NoError(t, ix.PutRecord("doc.md", rec, lex, index.LineIndex{}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newStore(t, Options{})
			require.NoError(t, s.CreateProject("ns", "proj"))
			nsWrite(t, s, "ns", "proj", "doc.md", body)
			projectPath, err := s.getProjectPath("ns", "proj")
			require.NoError(t, err)
			tc.break_(t, s, projectPath)

			res, err := s.SearchFiles("ns", "proj", textQuery(t, "beacon"), "content")
			require.NoError(t, err)
			require.Len(t, res, 1, "a substring match is never dropped")
			require.Contains(t, res[0].Snippet, "beacon")
			require.Equal(t, 0, res[0].Offset, "no record of these lines, so no position")
		})
	}
}
