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
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
// The prohibition is what it has always been — nothing turns a byte position into a line
// — and no function in internal/storage may
//
//   - count newlines — Count(…, "\n") — or take the length of a newline Split, which is
//     the same count spelled differently; or
//   - advance anything under a newline comparison, which is the count written by hand.
//
// The one exception is lexicalScan, which IS the write-side scan: it is handed a
// document's text, never a byte offset from a search, and the line it counts is the line
// a term begins on, recorded when the document lands.
//
// # It walks internal/lexeme too, with NO exception there, 2026-09-09
//
// The tokenizer moved behind internal/lexeme. Its tokens carry a byte SPAN and no line —
// a line is meaningless for three of the four things the seam is handed (a path, a chunk's
// text, a question) — so lexicalScan stayed here, deriving the line from the span, and the
// allowlist above is unchanged. What is new is that the package the scan moved INTO is
// walked as well and has no allowlisted name at all: if a line were ever counted there, the
// prohibition would have stopped covering the one operation it was written for while
// staying green. That is strictly stronger than what stood before.
//
// # What changed under it
//
// Its MESSAGE did, because the arrangement it described is gone. It used to say that a
// search names a line by looking a byte position up in what the write-side scan
// recorded. There is no such lookup: the substring walk reads the document to decide
// whether it matches at all, so it looks for the query IN THE LINES (phraseAt), and the
// line it reports is the index of the line it found the words on. That is not a
// conversion — there is no byte position into the document at any point in it — and it is
// why removing the recorded boundaries, the per-search hash that validated them and the
// degradation to position 0 when they described other bytes took nothing away.
//
// # What it does not catch
//
// A conversion could still be written as a loop over a slice with a switch instead of an
// if, or by a helper in another package. Nor does it distinguish a line found by looking
// in lines from one derived from a byte offset by accumulating line lengths — the second
// mentions no newline literal and would pass. Syntax anchors are floors.
//
// The ceiling is behavioural and is TestTheWalkNamesItsLineFromTheDocumentItRead, which
// makes the index describe a document that does not exist and requires the walk to report
// the truth anyway, and TestASubstringMatchNeedsNoIndexForItsPosition, which moves a file
// under the index and requires the position to move with the file.
func TestNoPlaceConvertsAByteOffsetToALine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoPlaceConvertsAByteOffsetToALine")()
	// The single function permitted to advance a position under a newline comparison.
	const makesTheLines = "lexicalScan"

	fset := token.NewFileSet()

	// This package, and the package the tokenizer moved into. The second has no
	// allowlisted name: makesTheLines is compared against the file's directory as well as
	// its function, so a function called lexicalScan in internal/lexeme would NOT be
	// exempt.
	type dir struct {
		path  string
		allow string
	}
	var files []struct {
		dir   string
		name  string
		allow string
	}
	for _, d := range []dir{{".", makesTheLines}, {"../lexeme", ""}} {
		entries, derr := os.ReadDir(d.path)
		require.NoError(t, derr, d.path)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			files = append(files, struct {
				dir   string
				name  string
				allow string
			}{d.path, name, d.allow})
		}
	}

	var found []string
	scanned := 0
	for _, e := range files {
		name := filepath.Join(e.dir, e.name)
		allow := e.allow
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
					if (allow != "" && fn.Name.Name == allow) || !mentionsNewline(node.Cond) {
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
		"the scan found %d source files under internal/storage and internal/lexeme; the "+
			"walker is broken", scanned)
	require.GreaterOrEqual(t, countIn(files, "../lexeme"), 3,
		"the walk reaches internal/lexeme, where the tokenizer is")
	require.Empty(t, found,
		"nothing turns a byte position into a line: a search that reads a document finds its "+
			"match in that document's lines and reports the line it found it on, and the only "+
			"line ever counted is counted in "+makesTheLines+", where a document lands")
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

// TestTheResolutionNeedsNoDocument is the behavioural half, and it is not an argument
// about which functions are called — it removes the documents from the working tree and
// derives anyway.
//
// Everything that DECIDES survives that: the term derivation scores from the maintained
// BM25 statistics (102ec21) and names its part from the stored spans and vectors. The one
// thing that does not survive is the candidate's WORDS, and that is the point of carrying
// them — words come from the document, so a document that is gone has none to give, and
// the candidate says so by carrying nothing rather than by pointing at a file nobody can
// open.
func TestTheResolutionNeedsNoDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheResolutionNeedsNoDocument")()
	s, st, parts := bytePositionFixture(t)

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	for path := range parts {
		require.NoError(t, os.Remove(filepath.Join(projectPath, path)))
	}

	lexHalf := termsOf(t, s, "ns", "proj", "beacon harbour")
	require.Equal(t, len(parts), lexHalf.Len(), "the term derivation scores from the index, not the tree")

	for cd := range lexHalf.All() {
		at := cd.Chunk()
		require.True(t, at.Resolved(),
			"%s: the part comes from the store, which still holds it", cd.Key())
		require.NotNil(t, at.Vector(), "%s: and the part's own vector with it", cd.Key())
		require.Empty(t, at.Text(),
			"%s: the words come from the document, and the document is gone", cd.Key())

		// The span is a stored part's own, not something derived from a document
		// nobody can read.
		stored, ferr := st.FileChunks(cd.Key())
		require.NoError(t, ferr)
		var found bool
		for _, c := range stored {
			if c.Part().Ordinal() == at.Part().Ordinal() {
				require.Equal(t, c.Span(), at.Span(), "%s: the part's own span", cd.Key())
				require.Equal(t, c.Vector().Values(), at.Vector().Values(),
					"%s: and the part's own vector", cd.Key())
				found = true
			}
		}
		require.True(t, found, "%s: the part the candidate names is one the store holds", cd.Key())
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
	defer testspan.Open(t, testspan.Assert, "TestEachDocumentIsReadOnceWhenItIsWritten")()
	s, st, parts := bytePositionFixture(t)

	projectPath, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	for path := range parts {
		data, rerr := os.ReadFile(filepath.Join(projectPath, path))
		require.NoError(t, rerr)

		stored, ferr := st.FileChunks(path)
		require.NoError(t, ferr)
		split := chunking.SplitHeadings(string(data))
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

		split := chunking.SplitHeadings(body)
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
	s.concludeVectorPass("ns", "proj", 0, 0)
	return s, st, parts
}

// TestTheWalkNamesItsLineFromTheDocumentItRead is the behavioural half of the anchor
// above, and it is not an argument about which functions are called: it makes the index
// say something else and requires the walk to report the truth anyway.
//
// The predecessor asserted the opposite — it poisoned recorded line boundaries and
// required the walk to report the POISONED line, because the line came from a record.
// There is no record any more. The walk reads the document to decide whether it matches
// at all, so the line it reports is the line it saw the words on, and no stored thing can
// move it. What survives from the predecessor is its method: an implementation that got
// its line from somewhere else fails this, whatever the parser anchor can or cannot see.
func TestTheWalkNamesItsLineFromTheDocumentItRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheWalkNamesItsLineFromTheDocumentItRead")()
	const body = "# title\n\nfiller line\nanother filler\nthe beacon was rebuilt\nand more filler\n"

	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	nsWrite(t, s, "ns", "proj", "doc.md", body)

	// The fixture's own arithmetic, so nothing below is compared against a number the
	// implementation produced.
	require.Equal(t, 4, strings.Count(body[:strings.Index(body, "beacon")], "\n"),
		"the match is on line 4")

	ix := s.indexForRead("ns", "proj")
	require.NotNil(t, ix)
	rec, found, err := ix.GetRecord("doc.md")
	require.NoError(t, err)
	require.True(t, found, "the write recorded the file")

	// The record now describes a document that does not exist: a different etag, and
	// bigrams that still admit the query so the gate does not skip the read. Anything
	// that took a position from the index would have to take it from this.
	rec.Etag = "0000000000000000000000000000000000000000000000000000000000000000"
	require.NoError(t, ix.PutRecord("doc.md", rec, lexicalDoc("doc.md", []byte(body), recency.Unlanded())))

	res, err := exactSearch(s, "ns", "proj", textQuery(t, "beacon"), "content")
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Contains(t, res[0].Snippet, "beacon", "the match itself is unaffected")
	require.Equal(t, 4, res[0].Offset,
		"the walk reports the line it read the words on; nothing else has a say")
}

// TestASubstringMatchNeedsNoIndexForItsPosition is the other half of the same seam: the
// exact path requires no index, does not acquire one here, and reports a real position
// in every state the index can be in.
//
// The predecessor asserted position 0 in all three of these — the absence of a position —
// because the boundaries the walk looked its byte offset up in were absent, stale or
// pre-dating the bucket. The second case is the one that mattered: a file whose bytes
// changed outside the write path reported NO position until a sweep re-derived its
// boundaries. That window is closed by the walk reading the file it is reporting on.
func TestASubstringMatchNeedsNoIndexForItsPosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASubstringMatchNeedsNoIndexForItsPosition")()
	const body = "# title\n\nfiller line\nanother filler\nthe beacon was rebuilt\n"

	for _, tc := range []struct {
		name   string
		break_ func(t *testing.T, s *FSGitStorage, projectPath string)
		want   int
	}{
		{"nothing recorded at all", func(t *testing.T, s *FSGitStorage, _ string) {
			require.NoError(t, s.indexForRead("ns", "proj").DeleteRecord("doc.md"))
		}, 4},
		{"the file changed outside the write path", func(t *testing.T, s *FSGitStorage, projectPath string) {
			// Two lines are inserted above the match, and no index is told. The walk
			// reads what is there, so the position moves with the document.
			require.NoError(t, os.WriteFile(filepath.Join(projectPath, "doc.md"),
				[]byte("# title\n\n"+body), 0o644))
		}, 6},
		{"an index that knows nothing of positions", func(t *testing.T, s *FSGitStorage, _ string) {
			ix := s.indexForRead("ns", "proj")
			rec, _, err := ix.GetRecord("doc.md")
			require.NoError(t, err)
			require.NoError(t, ix.PutRecord("doc.md", rec, index.LexDoc{}))
		}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newStore(t, Options{})
			require.NoError(t, s.CreateProject("ns", "proj"))
			nsWrite(t, s, "ns", "proj", "doc.md", body)
			projectPath, err := s.getProjectPath("ns", "proj")
			require.NoError(t, err)
			tc.break_(t, s, projectPath)

			res, err := exactSearch(s, "ns", "proj", textQuery(t, "beacon"), "content")
			require.NoError(t, err)
			require.Len(t, res, 1, "a substring match is never dropped")
			require.Contains(t, res[0].Snippet, "beacon")
			require.Equal(t, tc.want, res[0].Offset, "the line the walk read the words on")
		})
	}
}

// countIn is how many of the walked files came from one directory, so the anchor can assert
// that its walk actually reached the package it was widened to rather than silently
// scanning one directory and passing.
func countIn(files []struct {
	dir   string
	name  string
	allow string
}, dir string) int {
	n := 0
	for _, f := range files {
		if f.dir == dir {
			n++
		}
	}
	return n
}
