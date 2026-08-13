package ranking

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The functions permitted to write each unexported field, enumerated by name.
//
// This is deliberately an ALLOWLIST OF FUNCTIONS and not "anything in candidates.go":
// the property being defended is that a candidate can only come from Add, and a rule
// scoped to a file would let the next helper added to that file quietly become a
// second way in. Adding a name here is a decision a reviewer has to make on purpose.
var (
	// itemsWriters may append to or replace the ranking.
	//
	//   Add          — the external entry point; validates and copies.
	//   fromAdmitted — the internal one; takes []candidate, so its elements can only
	//                  have come out of a set, and there is nothing left to validate.
	itemsWriters = map[string]bool{"Add": true, "fromAdmitted": true}
	// bookkeepingWriters may write the two fields that describe the ranking.
	bookkeepingWriters = map[string]bool{"Add": true, "fromAdmitted": true}
	// candidateMakers may CONSTRUCT a candidate. This is the narrow one, and it is
	// what makes the enumeration above safe: fromAdmitted can re-emit candidates but
	// cannot invent one, so widening itemsWriters did not widen the set of things a
	// candidate can be made out of.
	candidateMakers = map[string]bool{"Add": true}
)

// TestAddIsTheOnlyWayIn is the mechanical half of the type's central claim.
//
// Unexported fields keep every other PACKAGE out — that part needs no test, the
// compiler enforces it. What no compiler enforces is this package's own discipline:
// a helper here could assemble a set directly and the type would still compile,
// still look built, and no longer be. So this parses the package's own non-test
// sources and enforces four rules.
//
// # What changed when fromAdmitted arrived, and why the anchor did not get weaker
//
// Before fromAdmitted, MMR and RRF re-emitted their results by calling Add, and one
// rule sufficed: nothing but Add writes items. fromAdmitted writes items too, so
// that rule alone would have had to be relaxed. It was not relaxed — it was SPLIT,
// and the half that matters was tightened:
//
//   - R3 (write items) now names two functions instead of one. On its own that is a
//     weakening.
//   - R2 (construct a candidate) names ONE, and did not exist before. fromAdmitted's
//     parameter is []candidate, an unexported element type with no exported field
//     and no constructor but Add, so it can only carry candidates Add already made.
//     Re-emitting is therefore not a way in, and R2 is what says so mechanically.
//
// Net: the package now proves that every candidate in every set was CONSTRUCTED by
// Add, which is strictly stronger than the old claim that every candidate was
// APPENDED by Add — the old rule was satisfied by Add re-validating, this one is
// satisfied by there being no other way to make one.
//
// # What it still catches
//
//   - a new helper that appends to items (R3) — the original bypass shape;
//     fromAdmitted is not a hole for it, because a caller still has to supply
//     []candidate and cannot manufacture the elements;
//   - a new helper that builds a candidate from unvalidated data (R2), whether it
//     reaches items or not;
//   - a composite literal that fills a set's fields directly, side-stepping both
//     writers (R1);
//   - any write to a candidate's vector after admission (R4), which is the aliasing
//     safety property fromAdmitted depends on.
//
// # What it does not catch, said plainly
//
// R4 sees `c.vector = x` and `c.vector[i] = x`. It does not see a vector passed to
// a function that writes through it — `copy(c.vector, …)`, or a slice handed to an
// external writer. Nothing in the package does either, and
// TestDerivedSetIsNotDisturbedByItsSource pins the behaviour a reader actually
// cares about; but the parser's guarantee stops at assignment, and pretending
// otherwise would be worse than saying so.
//
// It is written the way internal/archlint writes its anchors, including the
// non-vacuity floor: a scan that suddenly finds no files has broken, and a rule that
// passes because its detector stopped working is worse than no rule.
func TestAddIsTheOnlyWayIn(t *testing.T) {
	violations, scanned := scanEntryRules(t, ".")
	require.GreaterOrEqual(t, scanned, 4,
		"the scan found %d source files; the package has candidates.go, mmr.go, rrf.go and rerank.go — the walker is broken", scanned)
	require.Empty(t, violations)
}

// TestAddIsTheOnlyWayIn_DetectsBypasses is the self-test. The rule above passing
// proves nothing on its own — a detector that silently stopped working produces the
// same empty result as a package with nothing wrong in it. So the same scanner is
// pointed at testdata/bypass, which contains one function per rule written the way
// somebody would plausibly write it, and every one of them must be flagged.
//
// The go tool ignores testdata, so the fixture never reaches a build.
func TestAddIsTheOnlyWayIn_DetectsBypasses(t *testing.T) {
	violations, scanned := scanEntryRules(t, filepath.Join("testdata", "bypass"))
	require.Equal(t, 1, scanned, "the fixture is one file; the walker is broken")

	joined := strings.Join(violations, "\n")
	for _, want := range []string{
		"r1FillsASetLiteral",     // R1: a set literal with fields in it
		"r2ConstructsACandidate", // R2: a candidate built outside Add
		"r3WritesItems",          // R3: the original bypass shape
		"r3WritesBookkeeping",    // R3: dims and seen
		"r4WritesAVector",        // R4: replacing an admitted vector
		"r4WritesAVectorElement", // R4: writing through one
	} {
		require.Contains(t, joined, want,
			"the scanner did not flag %s; the rule it exercises has stopped working", want)
	}
	require.NotContains(t, joined, "zeroValueIsFine",
		"the zero value is the legitimate construction and must not be flagged — a rule that flags everything catches nothing")
}

// scanEntryRules parses every non-test .go file directly under dir and returns the
// rule violations and the number of files scanned. The "which tree" question is
// answered by the caller's choice of dir, exactly as internal/archlint does it, so
// the self-test can point the real scanner at the deliberately-bad fixture rather
// than at a copy of it that could drift.
func scanEntryRules(t *testing.T, dir string) (violations []string, scanned int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	fset := token.NewFileSet()

	note := func(pos token.Pos, fn, msg string) {
		violations = append(violations, fset.Position(pos).String()+" in "+fn+": "+msg)
	}

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		require.NoError(t, perr, name)
		scanned++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			where := fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					switch typeNameOf(node.Type) {
					case "VectorSearchCandidates":
						// R1: a set literal must be EMPTY. `VectorSearchCandidates{}`
						// is the zero value and grants nothing; anything with a field
						// in it is a set assembled past both writers.
						if len(node.Elts) > 0 {
							note(node.Pos(), where, "fills a VectorSearchCandidates literal; use Add or fromAdmitted")
						}
					case "candidate":
						// R2: only Add may construct one.
						if !candidateMakers[where] {
							note(node.Pos(), where, "constructs a candidate; only Add may")
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range node.Lhs {
						field, elem := assignedField(lhs)
						switch field {
						case "items":
							// R3
							if !itemsWriters[where] {
								note(node.Pos(), where, "writes items; only Add and fromAdmitted may")
							}
						case "seen", "dims":
							// R3, the bookkeeping half
							if !bookkeepingWriters[where] {
								note(node.Pos(), where, "writes "+field+"; only Add and fromAdmitted may")
							}
						case "vector":
							// R4: NO function may write a vector after admission —
							// not even Add, which builds its candidate whole rather
							// than assigning the field afterwards.
							what := "writes a candidate's vector"
							if elem {
								what = "writes an element of a candidate's vector"
							}
							note(node.Pos(), where, what+"; vectors are immutable after admission and fromAdmitted shares them")
						}
					}
				}
				return true
			})
		}
	}
	return violations, scanned
}

// typeNameOf returns the bare type name of a composite literal's type, for the two
// shapes that occur here: `T{…}` and `[]T{…}`.
func typeNameOf(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.ArrayType:
		return typeNameOf(t.Elt)
	}
	return ""
}

// assignedField reports which struct field an assignment's left-hand side writes,
// and whether it writes an ELEMENT of it (`x.f[i] = …`) rather than the field
// itself (`x.f = …`). It returns "" for anything that is not a field write.
func assignedField(lhs ast.Expr) (field string, elem bool) {
	switch e := lhs.(type) {
	case *ast.SelectorExpr:
		return e.Sel.Name, false
	case *ast.IndexExpr:
		if sel, ok := e.X.(*ast.SelectorExpr); ok {
			return sel.Sel.Name, true
		}
	}
	return "", false
}

// TestTheInternalPathCannotInventACandidate pins the property that makes R3's
// two-name allowlist safe, at the level the compiler works on rather than the
// parser: fromAdmitted is unexported, and its parameter is a slice of an unexported
// type with no exported field. No other package can name it, call it, or build an
// argument for it.
func TestTheInternalPathCannotInventACandidate(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "candidates.go", nil, 0)
	require.NoError(t, err)

	var sig *ast.FuncDecl
	var fields []*ast.Field
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "fromAdmitted" {
			sig = fn
		}
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "candidate" {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				fields = st.Fields.List
			}
		}
	}

	require.NotNil(t, sig, "fromAdmitted must live in candidates.go beside Add")
	require.True(t, ast.IsExported(sig.Name.Name) == false, "fromAdmitted must be unexported")
	require.Len(t, sig.Type.Params.List, 1)
	require.Equal(t, "candidate", typeNameOf(sig.Type.Params.List[0].Type),
		"fromAdmitted's argument must be []candidate: an unexported element type is what stops another package building one")

	require.NotEmpty(t, fields, "candidate must be a struct with fields")
	for _, f := range fields {
		for _, name := range f.Names {
			require.False(t, ast.IsExported(name.Name),
				"candidate.%s is exported; every field must be unexported or a candidate can be filled from outside", name.Name)
		}
	}
}
