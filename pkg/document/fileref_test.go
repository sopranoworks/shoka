package document

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The parity assertion that used to open this file is GONE, and its going is the point
// of the change that removed it.
//
// TestFileRefDateMatchesTheLibrariansRule compared this package's basename parse against
// pkg/librarian's DateLabel over every shape the rule distinguishes, because the two were
// two implementations of one rule and nothing but that table kept them in step. There is
// one implementation now (pkg/doctime.Parse, which both call), so the assertion says only
// that a function equals itself — it would pass whatever the rule did, including whatever
// it did wrongly, which is the exact opposite of what it was written to catch.
//
// What it was really pinning — WHICH NAMES CARRY A DATE — moved with the rule, to
// pkg/doctime's TestTheNameIsReadInEveryFormTheRuleAccepts, where its table is asserted
// against written-down expectations rather than against a sibling implementation. What
// stays here is this package's own business: that the parse runs once, at construction,
// through one unexported entry point — TestTheParseHappensOnlyAtConstruction below, which
// gained the pin that the entry point is a CALL into the shared rule and not a copy of it.

// TestAReferenceCostsNothingWhereItDoesNotEscape is the other half of "parsed once,
// here": the constructor is small enough to INLINE, so a reference that does not outlive
// its caller is built on the stack and the parse costs the corpus nothing per file.
//
// It is a real bound and it is easy to lose. The parse's entry point (date.go) is one
// call into pkg/doctime; letting that one line inline into NewFileRef drags the rule's
// own call into the constructor's inline budget, pushes it over, and every FileRef in
// every walk goes to the heap — 80 bytes a file, silently. The entry point is marked
// noinline for exactly this, and this test is what says so out loud.
//
// The path is dateless on purpose: a date would allocate its normalized label, which is
// the parse's own product and not the reference's cost.
func TestAReferenceCostsNothingWhereItDoesNotEscape(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReferenceCostsNothingWhereItDoesNotEscape")()
	got := testing.AllocsPerRun(200, func() {
		if NewFileRef("notes.md").Path() == "" {
			t.Fatal("the reference names nothing")
		}
	})
	require.Zero(t, got, "a reference that does not escape its caller must not reach the heap")
}

// TestDatelessIsAnAnswerAndTheZeroValueIsIt pins the absence semantics: a dateless
// path answers ok=false with an empty label, and NewFileRef("") IS the zero FileRef —
// so "not yet examined" is not a representable state of the type. The mechanical half
// (that answering cannot re-parse) is TestTheParseHappensOnlyAtConstruction.
func TestDatelessIsAnAnswerAndTheZeroValueIsIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDatelessIsAnAnswerAndTheZeroValueIsIt")()
	f := NewFileRef("notes.md")
	d, ok := f.Date()
	require.False(t, ok)
	require.Empty(t, d)
	require.Equal(t, "notes.md", f.Path())

	// The dereference is signature-forced (NewFileRef returns the file's one shared
	// reference now); the claim is unchanged — what it points at is the zero value.
	require.Zero(t, *NewFileRef(""), "*NewFileRef(\"\") must be the zero value: the empty basename's datelessness is a parsed answer, so the zero FileRef is not an unexamined state")

	// And the zero value stays refused where it always was: it names no file.
	_, err := NewChunk(NewFileRef(""), Part{}, 0, "")
	require.ErrorIs(t, err, ErrUnnamedChunk)
}

// TestTheConstructorsCarryTheReferenceNotACopy pins the document-level half of "one
// reference per file": what a chunk holds is the *FileRef it was constructed with —
// pointer identity, not a copy. The decode-path half (that the per-record loops hand
// every record of a file the same reference) is vectorindex's
// TestAFilesChunksHoldOneReference.
//
// The resolution leg is gone with Chunk.ResolvedAt: there is no third constructor to
// carry a reference through, because a resolved chunk IS the stored chunk the record
// read produced.
func TestTheConstructorsCarryTheReferenceNotACopy(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheConstructorsCarryTheReferenceNotACopy")()
	f := NewFileRef("2026-08-15-a.md")
	v := mustVec([]float64{1, 2})
	stored, err := NewStoredChunk(f, 0, Span{EndLine: 1, EndByte: 8}, []Window{{Vec: v}}, "", false)
	require.NoError(t, err)
	require.Same(t, f, stored.File(), "a stored chunk holds the reference it was handed")

	prov, err := NewChunk(f, Part{}, 3, "")
	require.NoError(t, err)
	require.Same(t, f, prov.File())

	// A nil reference names nothing and is refused exactly as the empty path is —
	// and the zero Chunk's accessors answer, they do not panic.
	_, err = NewChunk(nil, Part{}, 0, "")
	require.ErrorIs(t, err, ErrUnnamedChunk)
	_, err = NewStoredChunk(nil, 0, Span{}, []Window{{Vec: v}}, "", false)
	require.ErrorIs(t, err, ErrUnnamedChunk)
	var zero Chunk
	require.Empty(t, zero.Key())
	dd, ok := zero.File().Date()
	require.False(t, ok)
	require.Empty(t, dd)
}

// TestTheParseHappensOnlyAtConstruction is the mechanism behind "parsed once": it
// parses this package's production sources and asserts (a) date.go exports nothing —
// no package-level parser anybody could run over any string — and (b) nothing outside
// date.go calls into the parse except NewFileRef calling its entry point. With those
// two facts, Date cannot re-parse: it has nothing to call. The rule is pinned the way
// the entry anchors pin theirs — by the sources, not by inspection of a profile.
func TestTheParseHappensOnlyAtConstruction(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheParseHappensOnlyAtConstruction")()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	// Collect every function date.go declares, and check it exports none of them.
	dateFuncs := map[string]bool{}
	scanned := 0
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, perr, name)
		files[name] = f
		scanned++
	}
	require.GreaterOrEqual(t, scanned, 5, "the package has chunk.go, cosine.go, date.go, fileref.go and query.go; the walker is broken")
	require.Contains(t, files, "date.go", "the parse moved; move this test's rule with it")

	for _, decl := range files["date.go"].Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			dateFuncs[d.Name.Name] = true
			require.False(t, d.Name.IsExported(),
				"date.go exports %s; an exported parser is a second route to the fact", d.Name.Name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, n := range vs.Names {
						require.False(t, n.IsExported(),
							"date.go exports %s; the bounds are the parse's own business", n.Name)
					}
				}
			}
		}
	}
	require.True(t, dateFuncs["basenameDate"], "the parse entry point moved or was renamed; move this rule with it")

	// And date.go declares NOTHING BUT that entry point, whose body is one call into
	// the shared rule. This is what stops the copy coming back: a second
	// implementation of the parse would have to appear as a helper here (which this
	// refuses) or inside basenameDate itself (which the single call statement
	// refuses). It is mechanism, not a comment asking nicely — the parity test that
	// used to guard the copy is gone because there is no copy to guard.
	require.Len(t, dateFuncs, 1, "date.go declares more than the entry point; the parse is pkg/doctime's, not this package's")
	var entry *ast.FuncDecl
	for _, decl := range files["date.go"].Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "basenameDate" {
			entry = fn
		}
	}
	require.NotNil(t, entry)
	require.Len(t, entry.Body.List, 1, "basenameDate does more than call the rule")
	ret, ok := entry.Body.List[0].(*ast.ReturnStmt)
	require.True(t, ok, "basenameDate's one statement is not a return")
	require.Len(t, ret.Results, 1)
	call, ok := ret.Results[0].(*ast.CallExpr)
	require.True(t, ok, "basenameDate returns something other than a call")
	sel, ok := call.Fun.(*ast.SelectorExpr)
	require.True(t, ok, "basenameDate calls an unqualified function; the rule is in another package")
	pkg, ok := sel.X.(*ast.Ident)
	require.True(t, ok)
	require.Equal(t, "doctime", pkg.Name, "the parse must be the shared rule's")
	require.Equal(t, "Parse", sel.Sel.Name, "the parse must be the shared rule's step 1")

	// Every call to a date.go function from OUTSIDE date.go must be NewFileRef
	// calling the entry point. Inside date.go the helpers may call each other.
	for name, f := range files {
		if name == "date.go" {
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || !dateFuncs[id.Name] {
					return true
				}
				require.Equal(t, "NewFileRef", fn.Name.Name,
					"%s (%s) calls %s; the parse has one caller, NewFileRef", fn.Name.Name, name, id.Name)
				require.Equal(t, "basenameDate", id.Name,
					"NewFileRef calls %s directly; the parse has one entry point", id.Name)
				return true
			})
		}
	}
}
