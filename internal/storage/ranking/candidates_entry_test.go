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

// The functions permitted to do each of the things that could put a candidate into a
// set the constraint was never applied to, enumerated BY RECEIVER AND NAME.
//
// This is deliberately an allowlist of functions and not "anything in this file": the
// property being defended is that a candidate can only come from an admission, and a
// rule scoped to a file would let the next helper added to that file quietly become a
// second way in. Adding a name here is a decision a reviewer has to make on purpose.
//
// The keys are "Type.Method" for methods and a bare name for functions. That is what
// the split made necessary: there are now two methods called Add, one of which
// applies the vector constraint and one of which is defined by not having it, and a
// rule that could not tell them apart would have had to permit both everywhere.
var (
	// itemsWriters may append to or replace the ranking itself. Both are on the
	// base, which is the whole reason the base exists: one implementation of "a
	// candidate joins a ranking", shared by two sets that disagree about what may
	// join.
	//
	//   Candidates.admit  — the append, plus the uniqueness rule both sets share.
	//   baseFromAdmitted  — re-emission; its argument is []Candidate, whose elements
	//                       can only have come out of a set.
	itemsWriters = map[string]bool{"Candidates.admit": true, "baseFromAdmitted": true}
	// dimsWriters may write the vector set's width. Only the vector set has one.
	dimsWriters = map[string]bool{"VectorSearchCandidates.Add": true, "fromAdmitted": true}
	// baseWriters may replace a set's whole base. This is the bypass the split
	// creates and the language cannot see: both leaves hold a Candidates, so
	// `v.base = l.base` type-checks and would install candidates the vector
	// constraint never touched.
	baseWriters = map[string]bool{"fromAdmitted": true, "fromAdmittedLexical": true}
	// candidateMakers may CONSTRUCT a candidate. This is the narrow one, and it is
	// what makes the enumerations above safe: a re-emitter can pass candidates on
	// but cannot invent one. Each of the three applies the constraint of the set it
	// builds for — the vector set's Add and the conversion both call usableVector,
	// and the lexical set's Add has nothing to apply.
	candidateMakers = map[string]bool{
		"CalcRelevanceBetween":        true,
		"LexicalSearchCandidates.Add": true,
		"FromLexicalSearchCandidates": true,
	}
	// chunkMakers may CONSTRUCT a Chunk. Two, each validating, and each a distinct
	// state of the same thing: NewChunk (a named position, provisional or resolved,
	// with or without a vector) and NewStoredChunk (the decoder's state — a part at its
	// stored span, vector required). Chunk.ResolvedAt was the third and is gone with the
	// within-part offset it existed to write: a resolved chunk IS the stored chunk the
	// record read produced, so there is nothing to construct. A literal anywhere
	// else would be a chunk assembled past those checks — including the zero value,
	// which is the one thing admission refuses, so a helper returning `Chunk{}` on a
	// miss would be manufacturing the value the type exists to keep out of a ranking
	// rather than reporting that it found nothing.
	//
	// The type and its constructors live in internal/storage/document now — the
	// scanner walks that package's sources alongside this one's (TestAddIsTheOnlyWayIn
	// runs it over both dirs), so the rule moved WITH the type rather than lapsing
	// into vacuity here. In this package a chunk literal can only be spelled
	// qualified, `document.Chunk{}`, which is why typeNameOf resolves a qualified
	// type to its bare name: the compiler already refuses a FILLED cross-package
	// literal (the fields are unexported), and the qualified ZERO value is exactly
	// the manufactured miss the rule exists to catch.
	chunkMakers = map[string]bool{
		"NewChunk":       true,
		"NewStoredChunk": true,
	}
	// queryMakers may CONSTRUCT a Query. One, validating: a query that asks nothing
	// names no question, and NewQuery is where that is refused. The rule is Chunk's
	// R10 applied to the other operand of the same comparison — EVERY Query literal
	// is governed, including the zero value, which is exactly the meaningless
	// query-shaped value ("query", no fields that mean anything) this type was
	// declared to end. The scanner walks internal/storage/document too, and
	// typeNameOf resolves the qualified spelling, so `document.Query{}` written in
	// THIS package is caught by the same case.
	queryMakers = map[string]bool{"NewQuery": true}
	// partMakers may CONSTRUCT a non-empty Part. One, for the same reason: Part{} is
	// "no partition is known" and is legitimate everywhere, while a FILLED Part claims
	// a partition was in hand, and NewPart is where that claim is checked. A helper
	// that assembled `Part{ordinal: n, known: true}` would be manufacturing exactly the
	// difference between a provisional chunk and a resolved one.
	partMakers = map[string]bool{"NewPart": true}
	// fileRefMakers may CONSTRUCT a FileRef. One, and EVERY literal is governed, the
	// zero value included, exactly as Chunk's are: a FileRef carries a fact derived
	// from its path (the basename date, parsed at construction), so a literal anywhere
	// else could hold a date that does not match its path — or a path whose date was
	// never determined — and the zero literal is the manufactured names-nothing value,
	// which NewFileRef("") already spells as a constructor call.
	fileRefMakers = map[string]bool{"NewFileRef": true}
	// R12's subject — a FILLED Embedding literal — no longer exists to govern: the
	// vector-and-norm type moved to pkg/vector with unexported fields, so a filled
	// literal of it in this package does not compile. The COMPILER now enforces what
	// the rule enforced, which is stronger than a parser test, and the two rewrite
	// shapes the rule also caught (swapping a chunk's vector, writing its norm) are
	// covered by R4's field list, which names `vec`.
	// vectorReEmitters may call fromAdmitted — the function that turns a bare
	// []Candidate into a set claiming every one of them carries a usable vector.
	// Handed a lexical set's items it would produce exactly the value the type
	// exists to make impossible, with no assignment and no literal for the other
	// rules to catch.
	vectorReEmitters = map[string]bool{
		"VectorSearchCandidates.MMR":    true,
		"VectorSearchCandidates.Rerank": true,
		"VectorSearchCandidates.RRF":    true,
		"FromLexicalSearchCandidates":   true,
	}
	// lexicalMethods is the COMPLETE method set of LexicalSearchCandidates. Not a
	// permission list — an enumeration: the type's definition is that it promises
	// nothing about vectors, so a method that needed one would be a method whose
	// input the type does not guarantee, and the way that goes wrong is a gate
	// hoisted over a path with no vector arithmetic in it (8cb435c).
	lexicalMethods = map[string]bool{
		"Add": true, "Len": true, "Keys": true, "Relevance": true, "All": true,
		// RRF reads a key's position and never a vector — see rrf.go. It is
		// enumerated BY NAME rather than by a category ("fusion is fine"), because a
		// category is what a later vector-aware method would arrive through.
		"RRF": true,
	}
	// setTypes are the three whose composite literals must be empty.
	setTypes = map[string]bool{
		"Candidates":              true,
		"VectorSearchCandidates":  true,
		"LexicalSearchCandidates": true,
	}
)

// TestAddIsTheOnlyWayIn is the mechanical half of the vector type's central claim.
//
// Unexported fields keep every other PACKAGE out — that part needs no test, the
// compiler enforces it. What no compiler enforces is this package's own discipline:
// a helper here could assemble a set directly and the type would still compile,
// still look built, and no longer be. So this parses the package's own non-test
// sources and enforces seven rules.
//
// # What the split changed, and why the anchor did not get weaker
//
// Before the split there was one set and one entry, and R2 could say "only Add
// constructs a candidate". Now there are two sets, two Adds and a conversion, and
// three new shapes of bypass exist that none of the old rules could see:
//
//   - a candidate built by the LEXICAL Add — which applies no vector rule, correctly
//     — reaching a vector set. R2 still names who may construct, but the names now
//     carry their receiver, so "an Add" is no longer one thing.
//   - a whole base swapped between the two leaves (`v.base = l.base`). Both are
//     Candidates, so it type-checks. R3's baseWriters is the rule.
//   - a lexical set's items handed to fromAdmitted. No field is written and no
//     candidate is constructed, so R1-R4 all pass while the result is a vector set
//     full of candidates nothing checked. R7 is the rule.
//
// and one that the shape ITSELF could have created: an embedded base, whose admit
// would be promoted into both leaves and callable as `v.admit(…)`, indistinguishable
// from a method the type declares. R6 forbids embedding the base at all, which is why
// the leaves hold it as a named field.
//
// Net: what the package proves is stronger than before. Every candidate in a
// VectorSearchCandidates was constructed by a function that applied the vector
// constraint, and there is no path from a lexical candidate into a vector set except
// the conversion, which applies it.
//
// # What it does not catch, said plainly
//
// R4 sees `c.vector = x` and `c.vector[i] = x`. It does not see a vector passed to a
// function that writes through it — `copy(c.vector, …)`, or a slice handed to an
// external writer. Nothing in the package does either, and
// TestDerivedSetIsNotDisturbedByItsSource pins the behaviour a reader actually cares
// about; but the parser's guarantee stops at assignment, and pretending otherwise
// would be worse than saying so.
//
// It is written the way internal/archlint writes its anchors, including the
// non-vacuity floor: a scan that suddenly finds no files has broken, and a rule that
// passes because its detector stopped working is worse than no rule.
func TestAddIsTheOnlyWayIn(t *testing.T) {
	violations, scanned := scanEntryRules(t, ".")
	require.GreaterOrEqual(t, scanned, 7,
		"the scan found %d source files; the package has candidates.go, sentinels.go, vector_candidates.go, lexical_candidates.go, mmr.go, rrf.go and rerank.go — the walker is broken", scanned)
	require.Empty(t, violations)

	// The chunk moved to internal/storage/document, and the rules that govern it —
	// R4's vector writes, R9's field rewrites, R10's literals, R11's parts — moved
	// what they walk: the same scanner runs over that package's sources, so a helper
	// added THERE that assembled a chunk past its constructors is caught by the same
	// rule that would have caught it here.
	docViolations, docScanned := scanEntryRules(t, filepath.Join("..", "document"))
	require.GreaterOrEqual(t, docScanned, 5,
		"the document scan found %d source files; the package has chunk.go, cosine.go, date.go, fileref.go and query.go — the walker is broken", docScanned)
	require.Empty(t, docViolations)
}

// TestAddIsTheOnlyWayIn_DetectsBypasses is the self-test. The rule above passing
// proves nothing on its own — a detector that silently stopped working produces the
// same empty result as a package with nothing wrong in it. So the same scanner is
// pointed at testdata/bypass, which contains one case per rule written the way
// somebody would plausibly write it, and every one of them must be flagged.
//
// The go tool ignores testdata, so the fixture never reaches a build.
func TestAddIsTheOnlyWayIn_DetectsBypasses(t *testing.T) {
	violations, scanned := scanEntryRules(t, filepath.Join("testdata", "bypass"))
	require.Equal(t, 1, scanned, "the fixture is one file; the walker is broken")

	joined := strings.Join(violations, "\n")
	for _, want := range []string{
		"r1FillsASetLiteral",           // R1: a vector set literal with fields in it
		"r1FillsALexicalSetLiteral",    // R1: and the lexical one
		"r2ConstructsACandidate",       // R2: a candidate built outside an admission
		"r2ScoresACandidateItself",     // R2: a relevance nobody computed
		"r3WritesItems",                // R3: the original bypass shape
		"r3WritesBookkeeping",          // R3: dims and seen
		"r3SwapsTheBase",               // R3: the whole-base swap the split makes possible
		"r4WritesAVector",              // R4: replacing an admitted vector
		"r4WritesAVectorElement",       // R4: writing through one
		"r6EmbedsTheBase",              // R6: an embedded base promotes admission
		"r7ReEmitsLexicalItems",        // R7: lexical items laundered into a vector set
		"r8ComputesACosine",            // R8: vector arithmetic on the unconstrained type
		"r9WritesTheFile",              // R9: a candidate re-pointed at another document
		"r9WritesTheChunk",             // R9: …or at another part of the same one
		"r9WritesTheOrdinal",           // R9: …or the same rewrite one level down, inside the Chunk
		"r10BuildsAChunk",              // R10: a chunk assembled past the places "real" is checked
		"r10ReturnsTheZeroChunk",       // R10: …including the zero value, which names nothing
		"r9WritesTheOffset",            // R9: the position moved under a measurement
		"r9WritesTheWithinPartOffset",  // R9: the within-part position rewritten under its part
		"r9WritesTheSpan",              // R9: the part's coordinates moved under a stored measurement
		"r9PromotesAProvisionalChunk",  // R9: an unresolved chunk made to claim it was resolved
		"r11BuildsAPart",               // R11: a partition claimed where none was read
		"r4SwapsTheVec",                // R4: the chunk's vector replaced, relevance left standing
		"r10BuildsAQualifiedZeroChunk", // R10: the zero chunk manufactured under the moved type's qualified name
		"r10BuildsAQuery",              // R10 for Query: a query assembled past the place "asks something" is checked
		"r10ReturnsTheZeroQuery",       // R10 for Query: …including the zero value, which asks nothing
		"r9WritesTheText",              // R9 for Query: the question rewritten under its embedding
		"r10BuildsAFileRef",            // R10 for FileRef: a file assembled with a date that does not match its path
		"r10ReturnsTheZeroFileRef",     // R10 for FileRef: …including the zero value, which names nothing
		"r9WritesThePath",              // R9: the path rewritten under the date parsed from the old one
		"r9WritesTheDate",              // R9: the date rewritten under the path it claims to be derived from
		"r9ClaimsADate",                // R9: a dateless file made to claim a date nobody parsed
		"r9WritesThroughTheSharedFile", // R9: the shared reference written through, reaching every chunk of the file
	} {
		require.Contains(t, joined, want,
			"the scanner did not flag %s; the rule it exercises has stopped working", want)
	}
	require.NotContains(t, joined, "unknownPartIsFine",
		"the empty Part is 'no partition is known', which every provisional chunk holds; flagging it would make the unresolved state unrepresentable")
	// There is no "empty Chunk literal is fine" exemption to assert: unlike Part{},
	// the zero Chunk is exactly what admission refuses, so EVERY Chunk literal is
	// governed — the no-vector state is reached through NewChunk with a nil vector,
	// which is a constructor call and not a literal.
	require.NotContains(t, joined, "zeroValueIsFine",
		"the zero value is the legitimate construction and must not be flagged — a rule that flags everything catches nothing")
	// The fixture's lexical Add constructs a candidate with a nil vector, which is
	// the DESIGN and not a bypass. It is the case that proves the allowlists are
	// receiver-aware: a rule keyed on the bare name "Add" would either flag this or
	// would have had to permit the vector set's Add everywhere it permitted this one.
	require.NotContains(t, joined, "LexicalSearchCandidates.Add",
		"the lexical Add applying no vector rule is which set the constraint belongs to, stated in code; flagging it misreads the design")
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

	note := func(pos token.Pos, where, msg string) {
		violations = append(violations, fset.Position(pos).String()+" in "+where+": "+msg)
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
			// R6: no struct in this package may EMBED the base. An embedded
			// Candidates would promote admit into the embedding type, giving it a
			// way in that skips whatever constraint that type applies — and the call
			// site would look exactly like a method the type declares.
			if gen, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range gen.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, fld := range st.Fields.List {
						if len(fld.Names) == 0 && typeNameOf(fld.Type) == "Candidates" {
							note(fld.Pos(), ts.Name.Name,
								"embeds Candidates; admission would be promoted — hold it as a named field")
						}
					}
				}
				continue
			}

			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			recv := receiverTypeOf(fn)
			where := fn.Name.Name
			if recv != "" {
				where = recv + "." + fn.Name.Name
			}

			// R8: LexicalSearchCandidates' method set is enumerated, so a
			// vector-arithmetic method cannot be added to the type that promises no
			// vectors without this failing.
			if recv == "LexicalSearchCandidates" && !lexicalMethods[fn.Name.Name] {
				note(fn.Pos(), where,
					"is a method on LexicalSearchCandidates that its method set does not name; "+
						"an operation needing a vector goes through FromLexicalSearchCandidates")
			}

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					// R7
					if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "fromAdmitted" && !vectorReEmitters[where] {
						note(node.Pos(), where,
							"calls fromAdmitted; only the vector set's own operations and the conversion may, "+
								"because its argument is not required by the language to be vector candidates")
					}
				case *ast.CompositeLit:
					switch tn := typeNameOf(node.Type); {
					case setTypes[tn]:
						// R1: a set literal must be EMPTY. `T{}` is the zero value
						// and grants nothing; anything with a field in it is a set
						// assembled past every writer.
						if len(node.Elts) > 0 {
							note(node.Pos(), where, "fills a "+tn+" literal; use an admission or a re-emission")
						}
					case tn == "Candidate":
						// R2
						if !candidateMakers[where] {
							note(node.Pos(), where, "constructs a candidate; only an admission or the conversion may")
						}
					case tn == "Chunk":
						// R10: a Chunk may only be built by its constructors, which is
						// what makes "constructible only when it names something real"
						// mechanical rather than a convention.
						if !chunkMakers[where] {
							note(node.Pos(), where, "constructs a Chunk; only its validating constructors may, because they are where it is checked to name something")
						}
					case tn == "Part":
						// R11: a FILLED Part may only be built by NewPart. The EMPTY one
						// is the unknown part, which is a legitimate value anywhere — it
						// is what every provisional chunk holds — so it is not flagged,
						// exactly as an empty set literal is not.
						if len(node.Elts) > 0 && !partMakers[where] {
							note(node.Pos(), where, "fills a Part literal; only NewPart may claim a partition was known")
						}
					case tn == "FileRef":
						// R10, for the fact the file carries: a FileRef's date is
						// derived from its path by NewFileRef's one parse, so a
						// literal built anywhere else is a FileRef whose date may
						// not match its path — or was never determined at all.
						if !fileRefMakers[where] {
							note(node.Pos(), where, "constructs a FileRef; only NewFileRef may, because it is where the basename date is parsed")
						}
					case tn == "Query":
						// R10, for the other operand of the comparison: a Query may only
						// be built by NewQuery, where "a query asks something" is
						// checked. The zero value asks nothing and is governed too — a
						// helper returning Query{} on a miss would be manufacturing a
						// question nobody asked.
						if !queryMakers[where] {
							note(node.Pos(), where, "constructs a Query; only NewQuery may, because it is where a query is checked to ask something")
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range node.Lhs {
						field, elem := assignedField(lhs)
						switch field {
						case "items", "seen":
							// R3
							if !itemsWriters[where] {
								note(node.Pos(), where, "writes "+field+"; only Candidates.admit and baseFromAdmitted may")
							}
						case "dims":
							// R3, the width half
							if !dimsWriters[where] {
								note(node.Pos(), where, "writes dims; only the vector set's Add and fromAdmitted may")
							}
						case "base":
							// R3, and the one the split made possible: both leaves
							// hold a Candidates, so a swap between them type-checks.
							if !baseWriters[where] {
								note(node.Pos(), where, "writes base; a whole ranking may only be installed by a re-emission")
							}
						case "vec", "vector", "embedding", "norm":
							// R4: NO function may write a vector after admission —
							// not even Add, which builds its candidate whole rather
							// than assigning the field afterwards.
							//
							// `vec` is the chunk's vector today. The other three are
							// the names the nest had before pkg/vector took the inner
							// two out of this package's reach entirely (unexported
							// fields elsewhere do not compile here); they stay in the
							// list so a field reintroduced under an old name is caught
							// on arrival rather than after a rename of this rule.
							what := "writes a candidate's " + field
							if elem {
								what = "writes an element of a candidate's " + field
							}
							note(node.Pos(), where, what+"; vectors are immutable after admission and re-emissions share them")
						case "file", "chunk", "ordinal", "byteOffset", "part", "known", "offset", "span", "text",
							"path", "date", "dated":
							// R9: NO function may rewrite what a candidate REFERS TO. It
							// is R4's rule for the other half of the same fact: a
							// candidate's vector and its chunk are one measurement, and a
							// function that changed the document or the part under a
							// vector would leave a candidate claiming to have measured
							// something it did not — with a relevance that still looked
							// computed, and nothing in the result to show it.
							//
							// It names every field of the nest, because the pair became a
							// type and then grew: the candidate's chunk, the chunk's
							// file, part, byteOffset and span, and the part's own ordinal,
							// offset and known. Governing only the outer field would leave
							// `c.chunk.part.ordinal = n` — the same rewrite, two levels
							// down, on a value the constructor had already checked.
							//
							// `text` is the same rule for the Query: its text and its
							// vector are one measurement (the vector is OF the text), so
							// a text rewritten under an embedding would leave a query
							// carrying an answer to something it no longer asks.
							//
							// Two of them carry the whole design. `known` is the
							// difference between a provisional chunk and one that claims
							// it was resolved; `line` is the CONVERTED position, and a
							// function that could write it would be a second conversion,
							// or a first one performed on something nobody read a
							// document for.
							note(node.Pos(), where, "writes a candidate's "+field+
								"; what a candidate refers to is fixed when it is measured")
						}
					}
				}
				return true
			})
		}
	}
	return violations, scanned
}

// receiverTypeOf returns a method's receiver type name, dereferenced, or "" for a
// plain function. It is what lets the allowlists distinguish the two Adds.
func receiverTypeOf(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	return typeNameOf(t)
}

// typeNameOf returns the bare type name of a composite literal's or a field's type,
// for the shapes that occur here: `T{…}`, `[]T{…}`, `*T` — and `pkg.T{…}`, which is
// how a governed type is spelled from outside its package now that Chunk and Part
// live in internal/storage/document. Resolving the qualified spelling to the bare
// name is what keeps `document.Chunk{}` written in THIS package governed by the same
// R10 that governs `Chunk{}` written in that one; without it, moving the type would
// have quietly narrowed the rule to one of the two spellings.
func typeNameOf(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.ArrayType:
		return typeNameOf(t.Elt)
	case *ast.StarExpr:
		return typeNameOf(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}

// assignedField reports which struct field an assignment's left-hand side writes,
// and whether it writes an ELEMENT of it (`x.f[i] = …`) rather than the field
// itself (`x.f = …`). It returns "" for anything that is not a field write.
//
// A dereference is unwrapped: `*x.f = …` writes THROUGH the pointer field f, which
// since the FileRef became a shared reference is the write that would reach every
// chunk of a file at once — and for `vec` it is the same hazard R4 already names,
// one star away. A bare `*p = …` (no field) still reports "".
func assignedField(lhs ast.Expr) (field string, elem bool) {
	switch e := lhs.(type) {
	case *ast.StarExpr:
		if sel, ok := e.X.(*ast.SelectorExpr); ok {
			return sel.Sel.Name, false
		}
	case *ast.SelectorExpr:
		return e.Sel.Name, false
	case *ast.IndexExpr:
		if sel, ok := e.X.(*ast.SelectorExpr); ok {
			return sel.Sel.Name, true
		}
	}
	return "", false
}

// TestTheInternalPathCannotInventACandidate pins the property that makes the
// allowlists safe, at the level the compiler works on rather than the parser: the
// re-emitters are unexported and take a slice of an unexported type with no exported
// field. No other package can name one, call one, or build an argument for one.
//
// It also pins the shape the whole split rests on: neither leaf embeds anything. R6
// says so about the base by parsing; this says it about the leaves' declared fields,
// which is the same property approached from the type that would have inherited.
func TestTheInternalPathCannotInventACandidate(t *testing.T) {
	fset := token.NewFileSet()
	pkg, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	require.NoError(t, err)
	require.Contains(t, pkg, "ranking")

	reEmitters := map[string]*ast.FuncDecl{}
	structs := map[string]*ast.StructType{}
	for _, f := range pkg["ranking"].Files {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				switch fn.Name.Name {
				case "fromAdmitted", "fromAdmittedLexical", "baseFromAdmitted":
					reEmitters[fn.Name.Name] = fn
				}
			}
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok {
					structs[ts.Name.Name] = st
				}
			}
		}
	}

	for _, name := range []string{"fromAdmitted", "fromAdmittedLexical", "baseFromAdmitted"} {
		fn := reEmitters[name]
		require.NotNil(t, fn, "%s must exist: it is the only way a set is built from candidates already admitted", name)
		require.False(t, ast.IsExported(name), "%s must be unexported", name)
		require.Len(t, fn.Type.Params.List, 1)
		require.Equal(t, "Candidate", typeNameOf(fn.Type.Params.List[0].Type),
			"%s's argument must be []Candidate: an unexported element type is what stops another package building one", name)
	}

	cand := structs["Candidate"]
	require.NotNil(t, cand, "Candidate must be a struct")
	require.NotEmpty(t, cand.Fields.List)
	for _, f := range cand.Fields.List {
		for _, n := range f.Names {
			require.False(t, ast.IsExported(n.Name),
				"candidate.%s is exported; every field must be unexported or a candidate can be filled from outside", n.Name)
		}
	}

	for _, name := range []string{"VectorSearchCandidates", "LexicalSearchCandidates"} {
		st := structs[name]
		require.NotNil(t, st, "%s must be a struct", name)
		for _, f := range st.Fields.List {
			require.NotEmpty(t, f.Names,
				"%s has an embedded field; an embedded type's methods are promoted and admission must not be inheritable", name)
			for _, n := range f.Names {
				require.False(t, ast.IsExported(n.Name),
					"%s.%s is exported; another package could assign it a whole ranking the constraint never saw", name, n.Name)
			}
		}
	}
}
