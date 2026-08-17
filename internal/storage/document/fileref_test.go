package document

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/stretchr/testify/require"
)

// TestFileRefDateMatchesTheLibrariansRule is the parity assertion the second
// implementation exists under: basenameDate (date.go) duplicates pkg/librarian's
// filenameDate rule for rule, because the one rule cannot be shared across the module
// boundary (filenameDate is unexported in the published module, pkg never imports the
// root module, and this package imports nothing beyond pkg/vector and the standard
// library). So every shape the rule distinguishes is asserted equal against the
// librarian's own output — a later divergence fails here rather than drifting.
//
// The librarian's parse is reached through its exported composition: DateLabel over a
// Hit with the ZERO Modified time is exactly filenameDate(path) — the commit-time
// fallback only fires for a non-zero Modified (pkg/librarian/corpus.go:67-75) — so the
// comparison is against the rule's own output, not a re-statement of it.
func TestFileRefDateMatchesTheLibrariansRule(t *testing.T) {
	cases := []string{
		// Leading separated, all three separators, and the '-' case's slug form.
		"2026-08-15-fileref.md",
		"2026-08-15.md",
		"2026_08_15_notes.md",
		"2026.08.15.notes.md",
		// Mixed separators are not a leading separated date, and the '_' at the
		// second position keeps the embedded (hyphen-only) scan from reading it.
		"2026-08_15.md",
		// Leading compact, bounded right by end, by a non-digit, and NOT bounded.
		"20260815.md",
		"20260815-notes.md",
		"20260815x.md",
		"123456789-x.md",
		// Compact form saved only by plausibility: a 1234 year is not a date.
		"12345678-x.md",
		// Embedded hyphenated: mid-name, at the end, at the start after a letter,
		// and rejected when the year is preceded by a digit.
		"report-2026-07-22-foo.md",
		"report-2026-07-22.md",
		"x2026-08-15.md",
		"42026-08-15.md",
		// The FIRST PLAUSIBLE embedded date wins; an implausible earlier one is
		// passed over, not fatal.
		"a-1111-11-11-b-2026-08-15.md",
		// Plausibility bounds, both edges, both sides.
		"1900-01-01-x.md",
		"1899-12-31.md",
		"2999-12-31.md",
		"3000-01-01.md",
		"2026-77-99-bad.md",
		// Right boundary: a longer digit run is not truncated into a date.
		"2026-08-155.md",
		// The BASENAME is what is parsed: a dated directory does not date the file,
		// and a dated basename is found under any directory.
		"dir/2026-08-15-x.md",
		"2026-08-15-dir/notes.md",
		// Dateless, short, and empty.
		"notes.md",
		"a.md",
		"",
	}
	for _, path := range cases {
		want := librarian.DateLabel(librarian.Hit{Path: path})
		got, ok := NewFileRef(path).Date()
		require.Equal(t, want, got, "path %q: the two implementations of the one rule disagree", path)
		require.Equal(t, want != "", ok, "path %q: dated must be exactly 'the rule produced a label'", path)
	}
}

// TestDatelessIsAnAnswerAndTheZeroValueIsIt pins the absence semantics: a dateless
// path answers ok=false with an empty label, and NewFileRef("") IS the zero FileRef —
// so "not yet examined" is not a representable state of the type. The mechanical half
// (that answering cannot re-parse) is TestTheParseHappensOnlyAtConstruction.
func TestDatelessIsAnAnswerAndTheZeroValueIsIt(t *testing.T) {
	f := NewFileRef("notes.md")
	d, ok := f.Date()
	require.False(t, ok)
	require.Empty(t, d)
	require.Equal(t, "notes.md", f.Path())

	// The dereference is signature-forced (NewFileRef returns the file's one shared
	// reference now); the claim is unchanged — what it points at is the zero value.
	require.Zero(t, *NewFileRef(""), "*NewFileRef(\"\") must be the zero value: the empty basename's datelessness is a parsed answer, so the zero FileRef is not an unexamined state")

	// And the zero value stays refused where it always was: it names no file.
	_, err := NewChunk(NewFileRef(""), Part{}, 0)
	require.ErrorIs(t, err, ErrUnnamedChunk)
}

// TestTheConstructorsCarryTheReferenceNotACopy pins the document-level half of "one
// reference per file": what a chunk holds is the *FileRef it was constructed with —
// pointer identity, not a copy — and resolution carries the same pointer through. The
// decode-path half (that the per-record loops hand every record of a file the same
// reference) is vectorindex's TestAFilesChunksHoldOneReference.
func TestTheConstructorsCarryTheReferenceNotACopy(t *testing.T) {
	f := NewFileRef("2026-08-15-a.md")
	v := mustVec([]float64{1, 2})
	stored, err := NewStoredChunk(f, 0, Span{EndLine: 1, EndByte: 8}, v)
	require.NoError(t, err)
	require.Same(t, f, stored.File(), "a stored chunk holds the reference it was handed")

	resolved, err := stored.ResolvedAt(4)
	require.NoError(t, err)
	require.Same(t, f, resolved.File(), "resolution carries the reference through, it does not copy it")

	prov, err := NewChunk(f, Part{}, 3)
	require.NoError(t, err)
	require.Same(t, f, prov.File())

	// A nil reference names nothing and is refused exactly as the empty path is —
	// and the zero Chunk's accessors answer, they do not panic.
	_, err = NewChunk(nil, Part{}, 0)
	require.ErrorIs(t, err, ErrUnnamedChunk)
	_, err = NewStoredChunk(nil, 0, Span{}, v)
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
